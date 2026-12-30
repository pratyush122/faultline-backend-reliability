package faults

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	httpproxy "github.com/pratyush122/faultline-backend-reliability/internal/proxy/http"
	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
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
// Note: send_sigterm uses StopApp (graceful SIGTERM with 10s deadline fallback to SIGKILL).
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
		rt: rt,
		client: &http.Client{
			Timeout:       10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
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

		// Re-check cancellation before applying lifecycle side effects if cancel raced with 200 OK.
		if ctx.Err() != nil {
			relCtx, relCancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = c.releaseHeld(relCtx, controlURL, token, trig.TriggerID, true)
			relCancel()
			return false, nil
		}

		corrID := trig.Event.CorrelationID
		emit("crash_action_started", corrID, map[string]any{"action": action, "rule_id": trig.Rule.ID, "trigger_id": trig.TriggerID})
		actionErr := ExecuteLifecycleAction(ctx, c.rt, action)
		relCtx, relCancel := context.WithTimeout(context.Background(), 2*time.Second)
		relErr := c.releaseHeld(relCtx, controlURL, token, trig.TriggerID, true)
		relCancel()
		if actionErr != nil {
			emit("crash_action_failed", corrID, map[string]any{"action": action, "error": telemetry.SafeError(actionErr)})
			return true, fmt.Errorf("execute %s: %w", action, actionErr)
		}
		if relErr != nil {
			emit("trigger_release_failed", corrID, map[string]any{"trigger_id": trig.TriggerID, "error": telemetry.SafeError(relErr)})
		}
		emit("crash_action_completed", corrID, map[string]any{"action": action})

		if restart {
			if action != "restart_application" {
				if err := c.rt.StartApp(ctx); err != nil {
					emit("recovery_failed", corrID, map[string]any{"step": "start_app", "error": telemetry.SafeError(err)})
					return true, fmt.Errorf("restart app after %s: %w", action, err)
				}
			}
			emit("app_restarted", corrID, map[string]any{"after_action": action})
			if err := c.rt.WaitReady(ctx); err != nil {
				emit("recovery_failed", corrID, map[string]any{"step": "wait_ready", "error": telemetry.SafeError(err)})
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
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()

	switch resp.StatusCode {
	case http.StatusNoContent:
		return nil, false, nil
	case http.StatusOK:
		var trig httpproxy.TriggerEvent
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&trig); err != nil {
			return nil, false, fmt.Errorf("decode trigger event: %w", err)
		}
		return &trig, true, nil
	default:
		return nil, false, fmt.Errorf("trigger wait returned HTTP %d", resp.StatusCode)
	}
}

func (c *Controller) releaseHeld(ctx context.Context, controlURL, token, triggerID string, drop bool) error {
	body, _ := json.Marshal(struct {
		TriggerID string `json:"trigger_id,omitempty"`
		Drop      bool   `json:"drop"`
	}{TriggerID: triggerID, Drop: drop})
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
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusConflict {
		return nil // 409 means the held socket already closed/timed out.
	}
	return fmt.Errorf("trigger release returned HTTP %d", resp.StatusCode)
}
