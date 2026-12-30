package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/configs/schemas"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"
)

const (
	MaxConfigBytes       = 1 << 20 // 1 MiB
	MaxStartupTimeout    = 5 * time.Minute
	MaxSandboxTimeout    = 30 * time.Minute
	MaxSettleTimeout     = 5 * time.Minute
	MaxFaultDelay        = 60 * time.Second
	MaxDeployDuration    = 2 * time.Minute
	MinDeployInterval    = 10 * time.Millisecond
	MaxDeployInterval    = 5 * time.Second
	MinDrainTimeout      = 1 * time.Second
	MaxDrainTimeout      = 30 * time.Second
	MaxDeployWorkers     = 32
	MaxSandboxMemoryByte = 4 << 30 // 4 GiB
)

var (
	schemaOnce sync.Once
	schemaV1   *jsonschema.Schema
	schemaErr  error

	memPattern = regexp.MustCompile(`^([1-9][0-9]*)(MiB|GiB|MB|GB|M|G)$`)

	forbiddenEnvVars = map[string]struct{}{
		"PATH":                           {},
		"HOME":                           {},
		"USER":                           {},
		"SHELL":                          {},
		"ENV":                            {},
		"IFS":                            {},
		"LD_PRELOAD":                     {},
		"LD_AUDIT":                       {},
		"LD_LIBRARY_PATH":                {},
		"LD_ORIGIN_PATH":                 {},
		"GLIBC_TUNABLES":                 {},
		"BASH_ENV":                       {},
		"PYTHONPATH":                     {},
		"PYTHONHOME":                     {},
		"PYTHONSTARTUP":                  {},
		"PERL5OPT":                       {},
		"PERL5LIB":                       {},
		"RUBYOPT":                        {},
		"RUBYLIB":                        {},
		"NODE_OPTIONS":                   {},
		"NODE_PATH":                      {},
		"NODE_EXTRA_CERTS":               {},
		"SSL_CERT_FILE":                  {},
		"REQUESTS_CA_BUNDLE":             {},
		"HTTP_PROXY":                     {},
		"HTTPS_PROXY":                    {},
		"NO_PROXY":                       {},
		"DOCKER_HOST":                    {},
		"GITHUB_TOKEN":                   {},
		"GH_TOKEN":                       {},
		"AWS_ACCESS_KEY_ID":              {},
		"AWS_SECRET_KEY":                 {},
		"GOOGLE_CREDENTIALS":             {},
		"GOOGLE_APPLICATION_CREDENTIALS": {},
	}
)

// Config represents a validated Faultline v1 configuration file.
type Config struct {
	Version      string       `yaml:"version" json:"version"`
	Project      Project      `yaml:"project" json:"project"`
	Dependencies Dependencies `yaml:"dependencies" json:"dependencies"`
	Sandbox      Sandbox      `yaml:"sandbox" json:"sandbox"`
	Scenario     Scenario     `yaml:"scenario" json:"scenario"`
}

type Project struct {
	Name        string      `yaml:"name" json:"name"`
	Application Application `yaml:"application" json:"application"`
}

type Application struct {
	Image          string `yaml:"image" json:"image"`
	Port           int    `yaml:"port" json:"port"`
	HealthPath     string `yaml:"health_path" json:"health_path"`
	ReadinessPath  string `yaml:"readiness_path" json:"readiness_path"`
	StartupTimeout string `yaml:"startup_timeout" json:"startup_timeout"`
}

type Dependencies struct {
	Database DatabaseDependency `yaml:"database" json:"database"`
	Payment  *PaymentDependency `yaml:"payment,omitempty" json:"payment,omitempty"`
}

type DatabaseDependency struct {
	Type          string `yaml:"type" json:"type"`
	Version       string `yaml:"version" json:"version"`
	EnvVar        string `yaml:"env_var" json:"env_var"`
	ResetStrategy string `yaml:"reset_strategy" json:"reset_strategy"`
}

type PaymentDependency struct {
	Type   string `yaml:"type" json:"type"`
	Image  string `yaml:"image" json:"image"`
	EnvVar string `yaml:"env_var" json:"env_var"`
}

type Sandbox struct {
	CPULimit    float64 `yaml:"cpu_limit" json:"cpu_limit"`
	MemoryLimit string  `yaml:"memory_limit" json:"memory_limit"`
	PIDsLimit   int     `yaml:"pids_limit" json:"pids_limit"`
	Timeout     string  `yaml:"timeout" json:"timeout"`
	Network     string  `yaml:"network" json:"network"`
	Privileged  bool    `yaml:"privileged" json:"privileged"`
	Runtime     string  `yaml:"runtime,omitempty" json:"runtime,omitempty"`
}

type Scenario struct {
	Name         string       `yaml:"name" json:"name"`
	Type         string       `yaml:"type" json:"type"`
	Seed         *int64       `yaml:"seed,omitempty" json:"seed,omitempty"`
	Request      RequestSpec  `yaml:"request" json:"request"`
	Concurrency  *Concurrency `yaml:"concurrency,omitempty" json:"concurrency,omitempty"`
	Deploy       *DeploySpec  `yaml:"deploy,omitempty" json:"deploy,omitempty"`
	Fault        *FaultSpec   `yaml:"fault,omitempty" json:"fault,omitempty"`
	Recovery     *Recovery    `yaml:"recovery,omitempty" json:"recovery,omitempty"`
	Verification Verification `yaml:"verification" json:"verification"`
}

type RequestSpec struct {
	Method  string            `yaml:"method" json:"method"`
	Path    string            `yaml:"path" json:"path"`
	Headers map[string]string `yaml:"headers,omitempty" json:"headers,omitempty"`
	Body    map[string]any    `yaml:"body,omitempty" json:"body,omitempty"`
}

type Concurrency struct {
	Requests   int  `yaml:"requests" json:"requests"`
	Workers    int  `yaml:"workers" json:"workers"`
	UseBarrier bool `yaml:"use_barrier" json:"use_barrier"`
}

type DeploySpec struct {
	Duration        string `yaml:"duration,omitempty" json:"duration,omitempty"`
	RequestInterval string `yaml:"request_interval,omitempty" json:"request_interval,omitempty"`
	Workers         int    `yaml:"workers,omitempty" json:"workers,omitempty"`
	TriggerAfter    string `yaml:"trigger_after,omitempty" json:"trigger_after,omitempty"`
	DrainTimeout    string `yaml:"drain_timeout,omitempty" json:"drain_timeout,omitempty"`
	KeepAlive       *bool  `yaml:"keep_alive,omitempty" json:"keep_alive,omitempty"`
}

type FaultSpec struct {
	Component  string      `yaml:"component" json:"component"`
	Event      string      `yaml:"event" json:"event"`
	Match      *FaultMatch `yaml:"match,omitempty" json:"match,omitempty"`
	Action     string      `yaml:"action" json:"action"`
	Occurrence int         `yaml:"occurrence" json:"occurrence"`
	Delay      string      `yaml:"delay,omitempty" json:"delay,omitempty"`
	HTTPStatus int         `yaml:"http_status,omitempty" json:"http_status,omitempty"`
}

type FaultMatch struct {
	Method string `yaml:"method,omitempty" json:"method,omitempty"`
	Path   string `yaml:"path,omitempty" json:"path,omitempty"`
	Status int    `yaml:"status,omitempty" json:"status,omitempty"`
}

type Recovery struct {
	RestartApplication bool `yaml:"restart_application,omitempty" json:"restart_application,omitempty"`
	RetrySameRequest   bool `yaml:"retry_same_request,omitempty" json:"retry_same_request,omitempty"`
	MaxRetries         int  `yaml:"max_retries,omitempty" json:"max_retries,omitempty"`
}

type Verification struct {
	SettleTimeout string   `yaml:"settle_timeout" json:"settle_timeout"`
	Invariants    []string `yaml:"invariants" json:"invariants"`
}

// LoadFile reads, parses, schema-validates, and semantically validates a Faultline YAML config.
func LoadFile(path string) (*Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open config %q: %w", path, err)
	}
	defer f.Close()

	limited := io.LimitReader(f, MaxConfigBytes+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return nil, fmt.Errorf("read config %q: %w", path, err)
	}
	if len(data) > MaxConfigBytes {
		return nil, fmt.Errorf("config exceeds maximum size of %d bytes", MaxConfigBytes)
	}
	return ParseAndValidate(data)
}

// ParseAndValidate validates raw YAML bytes against Draft 2020-12 JSON Schema and security bounds.
func ParseAndValidate(data []byte) (*Config, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, errors.New("config is empty")
	}
	if len(data) > MaxConfigBytes {
		return nil, fmt.Errorf("config exceeds maximum size of %d bytes", MaxConfigBytes)
	}

	var raw any
	dec := yaml.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("parse yaml: %w", err)
	}
	// Reject multi-document YAML so configs cannot hide extra payloads.
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("multi-document YAML configs are not allowed")
	}

	schema, err := compiledSchemaV1()
	if err != nil {
		return nil, fmt.Errorf("compile schema: %w", err)
	}

	jsonBytes, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("normalize config: %w", err)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(jsonBytes))
	if err != nil {
		return nil, fmt.Errorf("decode normalized config: %w", err)
	}
	if err := schema.Validate(inst); err != nil {
		return nil, fmt.Errorf("schema validation failed: %w", err)
	}

	var cfg Config
	jdec := json.NewDecoder(bytes.NewReader(jsonBytes))
	jdec.DisallowUnknownFields()
	if err := jdec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("decode typed config: %w", err)
	}

	if err := validateSemantics(&cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// Validate checks a typed Config struct against Draft 2020-12 JSON Schema and semantic/security bounds.
func Validate(cfg *Config) error {
	if cfg == nil {
		return errors.New("config is nil")
	}
	schema, err := compiledSchemaV1()
	if err != nil {
		return fmt.Errorf("compile schema: %w", err)
	}
	jsonBytes, err := json.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("normalize config: %w", err)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(jsonBytes))
	if err != nil {
		return fmt.Errorf("decode normalized config: %w", err)
	}
	if err := schema.Validate(inst); err != nil {
		return fmt.Errorf("schema validation failed: %w", err)
	}
	return validateSemantics(cfg)
}

// ValidateSafePath verifies a URL path begins with a single '/', contains no traversal or
// control sequences, and cannot alter the target URL host when appended to http://127.0.0.1:port.
func ValidateSafePath(field, p string) error {
	if !strings.HasPrefix(p, "/") {
		return fmt.Errorf("%s must start with '/': %q", field, p)
	}
	if err := checkSafePath(field, p); err != nil {
		return err
	}
	if u, err := url.Parse("http://127.0.0.1:8000" + p); err != nil || u.Host != "127.0.0.1:8000" {
		return fmt.Errorf("%s alters target host or is invalid: %q", field, p)
	}
	return nil
}

func compiledSchemaV1() (*jsonschema.Schema, error) {
	schemaOnce.Do(func() {
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schemas.FaultlineV1))
		if err != nil {
			schemaErr = err
			return
		}
		compiler := jsonschema.NewCompiler()
		const schemaURL = "https://github.com/pratyush122/faultline-backend-reliability/schemas/faultline-v1.schema.json"
		if err := compiler.AddResource(schemaURL, doc); err != nil {
			schemaErr = err
			return
		}
		schemaV1, schemaErr = compiler.Compile(schemaURL)
	})
	return schemaV1, schemaErr
}

func validateSemantics(cfg *Config) error {
	if err := ValidateSafePath("project.application.health_path", cfg.Project.Application.HealthPath); err != nil {
		return err
	}
	if err := ValidateSafePath("project.application.readiness_path", cfg.Project.Application.ReadinessPath); err != nil {
		return err
	}
	if err := ValidateSafePath("scenario.request.path", cfg.Scenario.Request.Path); err != nil {
		return err
	}

	if err := checkBoundedDuration("project.application.startup_timeout", cfg.Project.Application.StartupTimeout, MaxStartupTimeout); err != nil {
		return err
	}
	if err := checkBoundedDuration("sandbox.timeout", cfg.Sandbox.Timeout, MaxSandboxTimeout); err != nil {
		return err
	}
	if err := checkBoundedDuration("scenario.verification.settle_timeout", cfg.Scenario.Verification.SettleTimeout, MaxSettleTimeout); err != nil {
		return err
	}

	if cfg.Sandbox.CPULimit < 0.05 {
		return fmt.Errorf("sandbox.cpu_limit (%v) must be at least 0.05", cfg.Sandbox.CPULimit)
	}
	memBytes, err := ParseMemoryBytes(cfg.Sandbox.MemoryLimit)
	if err != nil {
		return fmt.Errorf("sandbox.memory_limit: %w", err)
	}
	if memBytes > MaxSandboxMemoryByte {
		return fmt.Errorf("sandbox.memory_limit exceeds max %d bytes", MaxSandboxMemoryByte)
	}

	if err := checkEnvVar("dependencies.database.env_var", cfg.Dependencies.Database.EnvVar); err != nil {
		return err
	}
	if cfg.Dependencies.Payment != nil {
		if err := checkEnvVar("dependencies.payment.env_var", cfg.Dependencies.Payment.EnvVar); err != nil {
			return err
		}
		if cfg.Dependencies.Payment.EnvVar == cfg.Dependencies.Database.EnvVar {
			return errors.New("dependencies.database.env_var and dependencies.payment.env_var must be distinct")
		}
	}

	if cfg.Scenario.Type == "duplicate" {
		if cfg.Scenario.Concurrency == nil {
			return errors.New("scenario.concurrency is required for duplicate scenarios")
		}
		if cfg.Scenario.Concurrency.Workers > cfg.Scenario.Concurrency.Requests {
			return errors.New("scenario.concurrency.workers cannot exceed scenario.concurrency.requests")
		}
	}

	if cfg.Scenario.Type == "crash" && cfg.Scenario.Fault == nil {
		return errors.New("scenario.fault is required for crash scenarios")
	}

	if cfg.Scenario.Deploy != nil && cfg.Scenario.Type != "deploy" {
		return fmt.Errorf("scenario.deploy is only valid when scenario.type is \"deploy\" (got %q)", cfg.Scenario.Type)
	}
	if cfg.Scenario.Type == "deploy" {
		if err := ValidateDeployConfig(cfg); err != nil {
			return err
		}
	}

	if f := cfg.Scenario.Fault; f != nil {
		if cfg.Scenario.Type != "deploy" {
			if f.Component == "app_container" {
				return errors.New("scenario.fault.component \"app_container\" is only valid for deploy scenarios")
			}
			if f.Event == "during_shutdown" {
				return errors.New("scenario.fault.event \"during_shutdown\" is only valid for deploy scenarios")
			}
		}
		if f.Match != nil && f.Match.Path != "" {
			if err := checkSafePath("scenario.fault.match.path", f.Match.Path); err != nil {
				return err
			}
		}
		if f.Action == "delay_response" {
			if f.Delay == "" {
				return errors.New("scenario.fault.delay is required when action is delay_response")
			}
			if err := checkBoundedDuration("scenario.fault.delay", f.Delay, MaxFaultDelay); err != nil {
				return err
			}
		}
		if f.Action == "synthetic_http_error" && f.HTTPStatus == 0 {
			return errors.New("scenario.fault.http_status is required when action is synthetic_http_error")
		}
		if f.Component == "payment_proxy" && cfg.Dependencies.Payment == nil {
			return errors.New("dependencies.payment is required when fault.component is payment_proxy")
		}
		if f.Component == "postgres_proxy" && (f.Match != nil || f.HTTPStatus != 0) {
			return errors.New("fault.match and fault.http_status are not supported for postgres_proxy")
		}
	}
	if err := ValidateRequestHeaders("scenario.request.headers", cfg.Scenario.Request.Headers); err != nil {
		return err
	}

	return nil
}

// ValidateHTTPMethod checks that method is one of the allowed HTTP verbs.
func ValidateHTTPMethod(field, method string) error {
	switch strings.ToUpper(strings.TrimSpace(method)) {
	case "GET", "POST", "PUT", "PATCH", "DELETE":
		return nil
	default:
		return fmt.Errorf("%s unsupported HTTP method %q", field, method)
	}
}

// ValidateRequestHeaders rejects CRLF/NUL control characters and forbidden hop-by-hop/transport headers.
func ValidateRequestHeaders(field string, headers map[string]string) error {
	for k, v := range headers {
		if strings.ContainsAny(k, "\r\n\x00") || strings.ContainsAny(v, "\r\n\x00") {
			return fmt.Errorf("%s[%q] contains invalid control characters", field, k)
		}
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "host", "content-length", "transfer-encoding", "connection",
			"te", "upgrade", "trailer", "keep-alive", "proxy-connection":
			return fmt.Errorf("%s cannot override transport header %q", field, k)
		}
	}
	return nil
}

// ValidateDeployConfig validates deploy-scenario fault constraints and bounded timing parameters.
// Exported so runner.ValidateExecutionSupport enforces identical bounds for programmatic callers.
func ValidateDeployConfig(cfg *Config) error {
	if cfg == nil {
		return errors.New("config is nil")
	}
	if cfg.Scenario.Fault == nil {
		return errors.New("scenario.fault is required for deploy scenarios")
	}
	f := cfg.Scenario.Fault
	if f.Component != "app_container" {
		return fmt.Errorf("deploy scenarios require fault.component \"app_container\" (got %q)", f.Component)
	}
	if f.Event != "during_shutdown" {
		return fmt.Errorf("deploy scenarios require fault.event \"during_shutdown\" (got %q)", f.Event)
	}
	switch f.Action {
	case "send_sigterm", "send_sigkill", "stop_application", "kill_application", "restart_application":
	default:
		return fmt.Errorf("deploy scenarios require a container lifecycle fault action (got %q)", f.Action)
	}
	if f.Delay != "" || f.HTTPStatus != 0 || f.Match != nil {
		return errors.New("deploy scenarios do not support fault.delay, fault.http_status, or fault.match")
	}
	if d := cfg.Scenario.Deploy; d != nil {
		dur := 6 * time.Second
		if d.Duration != "" {
			if err := checkBoundedDuration("scenario.deploy.duration", d.Duration, MaxDeployDuration); err != nil {
				return err
			}
			dur, _ = time.ParseDuration(d.Duration)
		}
		if d.RequestInterval != "" {
			if err := checkBoundedDuration("scenario.deploy.request_interval", d.RequestInterval, MaxDeployInterval); err != nil {
				return err
			}
			interval, _ := time.ParseDuration(d.RequestInterval)
			if interval < MinDeployInterval {
				return fmt.Errorf("scenario.deploy.request_interval (%s) must be at least %s", interval, MinDeployInterval)
			}
		}
		trig := 1200 * time.Millisecond
		if d.TriggerAfter != "" {
			if err := checkBoundedDuration("scenario.deploy.trigger_after", d.TriggerAfter, MaxDeployDuration); err != nil {
				return err
			}
			trig, _ = time.ParseDuration(d.TriggerAfter)
		}
		if trig >= dur {
			return fmt.Errorf("scenario.deploy.trigger_after (%s) must be less than scenario.deploy.duration (%s)", trig, dur)
		}
		if d.DrainTimeout != "" {
			if err := checkBoundedDuration("scenario.deploy.drain_timeout", d.DrainTimeout, MaxDrainTimeout); err != nil {
				return err
			}
			dt, _ := time.ParseDuration(d.DrainTimeout)
			if dt < MinDrainTimeout {
				return fmt.Errorf("scenario.deploy.drain_timeout (%s) must be at least %s", dt, MinDrainTimeout)
			}
		}
		if d.Workers < 1 || d.Workers > MaxDeployWorkers {
			return fmt.Errorf("scenario.deploy.workers (%d) must be between 1 and %d", d.Workers, MaxDeployWorkers)
		}
	}
	return nil
}

func checkSafePath(field, p string) error {
	lower := strings.ToLower(p)
	if strings.Contains(p, "..") || strings.Contains(p, "\\") || strings.HasPrefix(p, "//") ||
		strings.Contains(lower, "%2e%2e") || strings.Contains(lower, "%2e.") ||
		strings.Contains(lower, ".%2e") || strings.Contains(lower, "%5c") ||
		strings.Contains(lower, "%2f%2f") || strings.Contains(lower, "%00") ||
		strings.ContainsAny(p, "\r\n\x00#") {
		return fmt.Errorf("%s contains unsafe path sequence: %q", field, p)
	}
	return nil
}

func checkEnvVar(field, name string) error {
	if _, forbidden := forbiddenEnvVars[name]; forbidden {
		return fmt.Errorf("%s cannot override protected environment variable %q", field, name)
	}
	if strings.HasPrefix(name, "AWS_") || strings.HasPrefix(name, "FAULTLINE_") {
		return fmt.Errorf("%s cannot override reserved prefix variable %q", field, name)
	}
	return nil
}

func checkBoundedDuration(field, raw string, max time.Duration) error {
	d, err := time.ParseDuration(raw)
	if err != nil {
		return fmt.Errorf("%s invalid duration %q: %w", field, raw, err)
	}
	if d <= 0 {
		return fmt.Errorf("%s must be greater than zero", field)
	}
	if d > max {
		return fmt.Errorf("%s (%s) exceeds maximum allowed (%s)", field, d, max)
	}
	return nil
}

// ParseMemoryBytes parses container memory strings like "512MiB", "1GiB", or "256M".
func ParseMemoryBytes(s string) (int64, error) {
	m := memPattern.FindStringSubmatch(s)
	if len(m) != 3 {
		return 0, fmt.Errorf("invalid memory limit format %q", s)
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("invalid memory value %q", s)
	}
	var mult int64
	switch m[2] {
	case "MiB", "M":
		mult = 1 << 20
	case "GiB", "G":
		mult = 1 << 30
	case "MB":
		mult = 1_000_000
	case "GB":
		mult = 1_000_000_000
	default:
		return 0, fmt.Errorf("unsupported memory unit %q", m[2])
	}
	if n > (1<<62)/mult {
		return 0, fmt.Errorf("memory limit overflows int64: %q", s)
	}
	return n * mult, nil
}
