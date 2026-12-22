package faults

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	httpproxy "github.com/pratyush122/faultline-backend-reliability/internal/proxy/http"
)

// EventCallback records lifecycle events into the runner's monotonic timeline.
type EventCallback func(component, eventType, corrID string, payload any)

// IsLifecycleAction reports whether action targets the target container lifecycle.
func IsLifecycleAction(action string) bool {
	switch action {
	case "kill_application", "stop_application", "send_sigterm", "send_sigkill", "restart_application":
		return true
	default:
		return false
	}
}

// ExecuteLifecycleAction applies a configured container fault using the Runtime interface.
func ExecuteLifecycleAction(ctx context.Context, rt domain.Runtime, action string) error {
	switch action {
	case "kill_application", "send_sigkill":
		return rt.KillApp(ctx)
	case "stop_application", "send_sigterm":
		return rt.StopApp(ctx)
	case "restart_application":
		return rt.RestartApp(ctx)
	default:
		return fmt.Errorf("unsupported lifecycle action %q", action)
	}
}

// Controller coordinates proxy-triggered container lifecycle faults without giving the proxy a Docker socket.
type Controller struct {
	rt     domain.Runtime
	client *http.Client
}

// NewController constructs a crash controller operating on rt.
func NewController(rt domain.Runtime) *Controller {
	return &Controller{
		rt:     rt,
		client: &http.Client{Timeout: 10 * time.Second},
	}
}

// WatchAndApply long-polls the proxy's authenticated /trigger/wait endpoint until the fault fires
// or ctx is canceled, executes the Docker lifecycle action, aborts the held response, and optionally
// restarts the app and waits for readiness.
func (c *Controller) WatchAndApply(
	ctx context.Context,
	controlURL, token, action string,
	restart bool,
	onEvent EventCallback,
) (bool, error) {
	if !IsLifecycleAction(action) {
		return false, fmt.Errorf("unsupported lifecycle action %q", action)
	}
	emit := func(evType, corrID string, payload any) {
		if onEvent != nil {
			onEvent("fault-engine", evType, corrID, payload)
		}
	}

	for {
		if ctx.Err() != nil {
			return false, nil
		}
		trig, ok, err := c.waitOnce(ctx, controlURL, token)
		if err != nil {
			if ctx.Err() != nil {
				return false, nil
			}
			return false, err
		}
		if !ok {
			continue
		}

		corrID := trig.Event.CorrelationID
		emit("crash_action_started", corrID, map[string]any{"action": action, "rule_id": trig.Rule.ID})
		actionErr := ExecuteLifecycleAction(ctx, c.rt, action)
		_ = c.releaseHeld(context.Background(), controlURL, token, true)
		if actionErr != nil {
			emit("crash_action_failed", corrID, map[string]any{"action": action, "error": actionErr.Error()})
			return true, fmt.Errorf("execute %s: %w", action, actionErr)
		}
		emit("crash_action_completed", corrID, map[string]any{"action": action})

		if restart {
			if action != "restart_application" {
				if err := c.rt.StartApp(ctx); err != nil {
					emit("recovery_failed", corrID, map[string]any{"step": "start_app", "error": err.Error()})
					return true, fmt.Errorf("restart app after %s: %w", action, err)
				}
				emit("app_restarted", corrID, map[string]any{"after_action": action})
			}
			if err := c.rt.WaitReady(ctx); err != nil {
				emit("recovery_failed", corrID, map[string]any{"step": "wait_ready", "error": err.Error()})
				return true, fmt.Errorf("wait app ready after %s: %w", action, err)
			}
			emit("app_recovered", corrID, map[string]any{"after_action": action})
		}
		return true, nil
	}
}

func (c *Controller) waitOnce(ctx context.Context, controlURL, token string) (*httpproxy.TriggerEvent, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, controlURL+"/trigger/wait?timeout=2s", nil)
	if err != nil {
		return nil, false, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusNoContent:
		return nil, false, nil
	case http.StatusOK:
		var trig httpproxy.TriggerEvent
		if err := json.NewDecoder(resp.Body).Decode(&trig); err != nil {
			return nil, false, fmt.Errorf("decode trigger event: %w", err)
		}
		return &trig, true, nil
	default:
		return nil, false, fmt.Errorf("trigger wait returned HTTP %d", resp.StatusCode)
	}
}

func (c *Controller) releaseHeld(ctx context.Context, controlURL, token string, drop bool) error {
	body, _ := json.Marshal(map[string]bool{"drop": drop})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, controlURL+"/trigger/release", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}
