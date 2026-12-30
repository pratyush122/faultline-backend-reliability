package sandbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/client"
	"github.com/docker/go-connections/nat"
	"github.com/jackc/pgx/v5"
	"github.com/pratyush122/faultline-backend-reliability/internal/config"
	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	httpproxy "github.com/pratyush122/faultline-backend-reliability/internal/proxy/http"
	pgproxy "github.com/pratyush122/faultline-backend-reliability/internal/proxy/postgres"
)

const (
	LabelManaged = "faultline.managed"
	LabelRunID   = "faultline.run_id"
	LabelRole    = "faultline.role"

	RelayImageDefault   = "faultline/netrelay:local"
	ProxyImageDefault   = "faultline/httpproxy:local"
	PGProxyImageDefault = "faultline/pgproxy:local"

	pgAdminUser    = "faultline"
	pgCheckoutUser = "checkout_app"
	pgPaymentUser  = "payment_app"
	pgROUser       = "faultline_ro"
)

type networkTopology struct {
	useBackend  bool
	pgInternal  bool
	pgBackend   bool
	payInternal bool
	payBackend  bool
}

func computeNetworkTopology(pgProxied, payProxied bool) networkTopology {
	return networkTopology{
		useBackend:  pgProxied || payProxied,
		pgInternal:  !pgProxied,
		pgBackend:   pgProxied || payProxied,
		payInternal: !payProxied,
		payBackend:  payProxied || pgProxied,
	}
}

// NewRunID generates a compact cryptographically random run identifier.
func NewRunID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "run-" + hex.EncodeToString(b), nil
}

// ResourceLabels builds standard labels so orphaned resources can always be cleaned up.
func ResourceLabels(runID, role string) map[string]string {
	labels := map[string]string{
		LabelManaged: "true",
		LabelRunID:   runID,
	}
	if role != "" {
		labels[LabelRole] = role
	}
	return labels
}

// BuildHardenedHostConfig returns a locked-down HostConfig for untrusted target containers.
// Target containers never get privileged mode, host networking, Docker socket, or host mounts.
func BuildHardenedHostConfig(cpuLimit float64, memBytes, pidsLimit int64, dropAllCaps bool, portBindings nat.PortMap) *container.HostConfig {
	return BuildHardenedHostConfigWithRuntime(cpuLimit, memBytes, pidsLimit, dropAllCaps, portBindings, "")
}

// BuildHardenedHostConfigWithRuntime applies all container hardening controls plus an optional
// OCI runtime (e.g., "runsc" for gVisor, "kata-runtime" for Kata, "kata-fc" for Firecracker).
func BuildHardenedHostConfigWithRuntime(cpuLimit float64, memBytes, pidsLimit int64, dropAllCaps bool, portBindings nat.PortMap, ociRuntime string) *container.HostConfig {
	nanoCPUs := int64(cpuLimit * 1e9)
	if nanoCPUs < 1_000_000 { // Prevent sub-millicore floats from truncating to 0 (unlimited CPU in Docker).
		nanoCPUs = 1_000_000
	}
	hc := &container.HostConfig{
		Privileged:   false,
		Runtime:      ociRuntime,
		NetworkMode:  "",
		SecurityOpt:  []string{"no-new-privileges:true"},
		PortBindings: portBindings,
		Tmpfs: map[string]string{
			"/tmp": "rw,noexec,nosuid,size=64m",
		},
		Resources: container.Resources{
			NanoCPUs:   nanoCPUs,
			Memory:     memBytes,
			MemorySwap: memBytes,
			PidsLimit:  &pidsLimit,
		},
	}
	if dropAllCaps {
		hc.CapDrop = []string{"ALL"}
	}
	return hc
}

// Manager owns isolated Docker networks and containers for a single test run.
type Manager struct {
	cli *client.Client

	runID           string
	internalNetID   string
	internalNetName string
	backendNetID    string
	backendNetName  string
	mgmtNetID       string
	mgmtNetName     string

	pgAdminPass    string
	pgCheckoutPass string
	pgPaymentPass  string
	pgROPass       string

	pgContainerID            string
	paymentContainerID       string
	paymentProxyContainerID  string
	postgresProxyContainerID string
	appContainerID           string
	relayContainerID         string

	AppBaseURL              string
	PaymentBaseURL          string
	PaymentProxyControlURL  string
	paymentProxyToken       string
	PostgresProxyControlURL string
	postgresProxyToken      string
	CheckoutROURL           string
	PaymentROURL            string
	PostgresHostURL         string

	appPort       int
	readinessPath string
	startupLimit  time.Duration
	readyClient   *http.Client
}

// StartOptions configures optional proxy containers and isolation runtime attached to the sandbox.
type StartOptions struct {
	RelayImage      string
	ProxyImage      string
	PGProxyImage    string
	Seed            int64
	PaymentRules    []httpproxy.FaultRule
	PostgresRules   []pgproxy.FaultRule
	EnableDemoMode  bool
	RuntimeOverride string
}

// NewDockerClient creates a Docker Engine SDK client using environment defaults and API negotiation.
func NewDockerClient() (*client.Client, error) {
	cli, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		return nil, fmt.Errorf("create docker client: %w", err)
	}
	return cli, nil
}

// NewManager initializes a sandbox manager for a single run ID.
func NewManager(cli *client.Client, runID string) *Manager {
	return &Manager{
		cli:             cli,
		runID:           runID,
		internalNetName: "faultline-run-" + runID,
		backendNetName:  "faultline-backend-" + runID,
		mgmtNetName:     "faultline-mgmt-" + runID,
		readyClient: &http.Client{
			Timeout:       1 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// Start provisions isolated networks, PostgreSQL 18, optional fake payment provider & payment proxy,
// target application (attached ONLY to internal: true network), and loopback netrelay.
func (m *Manager) Start(ctx context.Context, cfg *config.Config, opts StartOptions) error {
	relayImage := opts.RelayImage
	if relayImage == "" {
		relayImage = RelayImageDefault
	}
	proxyImage := opts.ProxyImage
	if proxyImage == "" {
		proxyImage = ProxyImageDefault
	}
	pgProxyImage := opts.PGProxyImage
	if pgProxyImage == "" {
		pgProxyImage = PGProxyImageDefault
	}
	m.appPort = cfg.Project.Application.Port
	m.readinessPath = cfg.Project.Application.ReadinessPath
	dur, err := time.ParseDuration(cfg.Project.Application.StartupTimeout)
	if err != nil {
		return fmt.Errorf("parse startup_timeout: %w", err)
	}
	m.startupLimit = dur

	memBytes, err := config.ParseMemoryBytes(cfg.Sandbox.MemoryLimit)
	if err != nil {
		return err
	}

	runtimeName := cfg.Sandbox.Runtime
	if strings.TrimSpace(opts.RuntimeOverride) != "" {
		runtimeName = opts.RuntimeOverride
	}
	runtimeProfile, err := ResolveRuntime(runtimeName)
	if err != nil {
		return err
	}
	if err := VerifyRuntimeAvailable(ctx, m.cli, runtimeProfile); err != nil {
		return err
	}

	// Generate per-run CSPRNG database passwords so untrusted target apps cannot reuse constants.
	if m.pgAdminPass, err = newRandomToken(); err != nil {
		return fmt.Errorf("generate postgres admin password: %w", err)
	}
	if m.pgCheckoutPass, err = newRandomToken(); err != nil {
		return fmt.Errorf("generate checkout DB password: %w", err)
	}
	if m.pgPaymentPass, err = newRandomToken(); err != nil {
		return fmt.Errorf("generate payment DB password: %w", err)
	}
	if m.pgROPass, err = newRandomToken(); err != nil {
		return fmt.Errorf("generate read-only DB password: %w", err)
	}

	topo := computeNetworkTopology(len(opts.PostgresRules) > 0, len(opts.PaymentRules) > 0)

	// 1. Create isolated internal network (no outbound internet egress for target app).
	intNet, err := m.cli.NetworkCreate(ctx, m.internalNetName, network.CreateOptions{
		Driver:   "bridge",
		Internal: true,
		Labels:   ResourceLabels(m.runID, "internal"),
	})
	if err != nil {
		return fmt.Errorf("create internal network: %w", err)
	}
	m.internalNetID = intNet.ID

	// 1b. Create isolated backend internal network when any proxy is active so target app cannot bypass proxies.
	if topo.useBackend {
		backNet, err := m.cli.NetworkCreate(ctx, m.backendNetName, network.CreateOptions{
			Driver:   "bridge",
			Internal: true,
			Labels:   ResourceLabels(m.runID, "backend"),
		})
		if err != nil {
			return fmt.Errorf("create backend network: %w", err)
		}
		m.backendNetID = backNet.ID
	}

	// 2. Create management network strictly for loopback port bindings on DB/payment/proxy/relay.
	mgmtNet, err := m.cli.NetworkCreate(ctx, m.mgmtNetName, network.CreateOptions{
		Driver:   "bridge",
		Internal: false,
		Labels:   ResourceLabels(m.runID, "mgmt"),
	})
	if err != nil {
		return fmt.Errorf("create management network: %w", err)
	}
	m.mgmtNetID = mgmtNet.ID

	// 3. Start PostgreSQL 18 container (keep default entrypoint caps needed by postgres init).
	pgImage := fmt.Sprintf("postgres:%s-alpine", cfg.Dependencies.Database.Version)
	pgHostPort, err := m.startPostgres(ctx, pgImage, topo)
	if err != nil {
		return err
	}
	m.PostgresHostURL = fmt.Sprintf("postgresql://%s:%s@127.0.0.1:%s/postgres", pgAdminUser, m.pgAdminPass, pgHostPort)
	m.CheckoutROURL = fmt.Sprintf("postgresql://%s:%s@127.0.0.1:%s/checkout_db", pgROUser, m.pgROPass, pgHostPort)
	m.PaymentROURL = fmt.Sprintf("postgresql://%s:%s@127.0.0.1:%s/payment_db", pgROUser, m.pgROPass, pgHostPort)

	if err := m.initDatabases(ctx); err != nil {
		return err
	}

	// 4. Optional PostgreSQL wire proxy (intercepts target app only; invariant checker stays direct on postgres:5432).
	appDBHost := "postgres:5432"
	if len(opts.PostgresRules) > 0 {
		token, err := newRandomToken()
		if err != nil {
			return fmt.Errorf("generate pgproxy control token: %w", err)
		}
		m.postgresProxyToken = token
		ctrlPort, err := m.startPGProxy(ctx, pgProxyImage, "postgres-proxy", "postgres_proxy", "postgres:5432", opts.Seed, token, opts.PostgresRules)
		if err != nil {
			return err
		}
		m.PostgresProxyControlURL = fmt.Sprintf("http://127.0.0.1:%s", ctrlPort)
		if err := waitHTTPReady(ctx, m.PostgresProxyControlURL+"/health", m.postgresProxyToken, m.startupLimit); err != nil {
			return fmt.Errorf("postgres-proxy readiness: %w", err)
		}
		appDBHost = "postgres-proxy:5432"
	}

	// 5. Optional fake payment provider with independent ledger DB (and optional HTTP fault proxy).
	appEnv := []string{
		fmt.Sprintf("%s=postgresql://%s:%s@%s/checkout_db", cfg.Dependencies.Database.EnvVar, pgCheckoutUser, m.pgCheckoutPass, appDBHost),
	}
	if opts.EnableDemoMode {
		appEnv = append(appEnv, "FAULTLINE_DEMO_MODE=true")
	}
	if cfg.Dependencies.Payment != nil {
		payHostPort, err := m.startPaymentProvider(ctx, cfg.Dependencies.Payment.Image, topo)
		if err != nil {
			return err
		}
		m.PaymentBaseURL = fmt.Sprintf("http://127.0.0.1:%s", payHostPort)
		if err := waitHTTPReady(ctx, m.PaymentBaseURL+"/ready", "", m.startupLimit); err != nil {
			return fmt.Errorf("payment-provider readiness: %w", err)
		}

		paymentTarget := "http://payment-provider:8001"
		if len(opts.PaymentRules) > 0 {
			token, err := newRandomToken()
			if err != nil {
				return fmt.Errorf("generate proxy control token: %w", err)
			}
			m.paymentProxyToken = token
			ctrlPort, err := m.startHTTPProxy(ctx, proxyImage, "payment-proxy", "payment_proxy", paymentTarget, opts.Seed, token, opts.PaymentRules)
			if err != nil {
				return err
			}
			m.PaymentProxyControlURL = fmt.Sprintf("http://127.0.0.1:%s", ctrlPort)
			if err := waitHTTPReady(ctx, m.PaymentProxyControlURL+"/health", m.paymentProxyToken, m.startupLimit); err != nil {
				return fmt.Errorf("payment-proxy readiness: %w", err)
			}
			paymentTarget = "http://payment-proxy:8080"
		}
		appEnv = append(appEnv, fmt.Sprintf("%s=%s", cfg.Dependencies.Payment.EnvVar, paymentTarget))
	}

	// 6. Start target application STRICTLY on the internal: true network (zero internet egress).
	if err := m.startApp(ctx, cfg, appEnv, memBytes, runtimeProfile.OCIRuntime); err != nil {
		return err
	}

	// 7. Start lightweight static Go relay bridging 127.0.0.1:<ephemeral> -> app:<port>.
	relayPort, err := m.startRelay(ctx, relayImage, fmt.Sprintf("app:%d", m.appPort))
	if err != nil {
		return err
	}
	m.AppBaseURL = fmt.Sprintf("http://127.0.0.1:%s", relayPort)

	return m.WaitReady(ctx)
}

func (m *Manager) ensureImage(ctx context.Context, ref string) error {
	if _, err := m.cli.ImageInspect(ctx, ref); err == nil {
		return nil
	}
	rc, err := m.cli.ImagePull(ctx, ref, image.PullOptions{})
	if err != nil {
		return fmt.Errorf("pull image %s: %w", ref, err)
	}
	defer rc.Close()
	if _, err := io.Copy(io.Discard, rc); err != nil {
		return fmt.Errorf("drain image pull %s: %w", ref, err)
	}
	return nil
}

func (m *Manager) startPostgres(ctx context.Context, ref string, topo networkTopology) (string, error) {
	if err := m.ensureImage(ctx, ref); err != nil {
		return "", err
	}
	pgPort := nat.Port("5432/tcp")
	hc := BuildHardenedHostConfig(1.0, 512<<20, 128, false, nat.PortMap{
		pgPort: {{HostIP: "127.0.0.1", HostPort: ""}},
	})
	primaryNetName := m.internalNetName
	primaryNetID := m.internalNetID
	if !topo.pgInternal {
		primaryNetName = m.backendNetName
		primaryNetID = m.backendNetID
	}
	resp, err := m.cli.ContainerCreate(ctx, &container.Config{
		Image: ref,
		Env: []string{
			"POSTGRES_USER=" + pgAdminUser,
			"POSTGRES_PASSWORD=" + m.pgAdminPass,
			"POSTGRES_DB=postgres",
		},
		ExposedPorts: nat.PortSet{pgPort: {}},
		Labels:       ResourceLabels(m.runID, "postgres"),
	}, hc, &network.NetworkingConfig{
		EndpointsConfig: map[string]*network.EndpointSettings{
			primaryNetName: {NetworkID: primaryNetID, Aliases: []string{"postgres"}},
		},
	}, nil, "faultline-"+m.runID+"-postgres")
	if err != nil {
		return "", fmt.Errorf("create postgres container: %w", err)
	}
	m.pgContainerID = resp.ID

	if topo.pgInternal && topo.pgBackend {
		if err := m.cli.NetworkConnect(ctx, m.backendNetID, resp.ID, &network.EndpointSettings{Aliases: []string{"postgres"}}); err != nil {
			return "", fmt.Errorf("connect postgres to backend network: %w", err)
		}
	}
	if err := m.cli.NetworkConnect(ctx, m.mgmtNetID, resp.ID, &network.EndpointSettings{}); err != nil {
		return "", fmt.Errorf("connect postgres to mgmt network: %w", err)
	}
	if err := m.cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		return "", fmt.Errorf("start postgres container: %w", err)
	}
	return m.hostPort(ctx, resp.ID, pgPort)
}

func (m *Manager) initDatabases(ctx context.Context) error {
	deadline := time.Now().Add(m.startupLimit)
	var adminConn *pgx.Conn
	for {
		c, err := pgx.Connect(ctx, m.PostgresHostURL)
		if err == nil {
			adminConn = c
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("postgres did not accept connections within %s: %w", m.startupLimit, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	defer adminConn.Close(ctx)

	bootstrap := []struct {
		label string
		sql   string
	}{
		{"create database checkout_db", `CREATE DATABASE checkout_db`},
		{"create database payment_db", `CREATE DATABASE payment_db`},
		{"create user checkout_app", fmt.Sprintf(`CREATE USER %s WITH PASSWORD '%s'`, pgCheckoutUser, m.pgCheckoutPass)},
		{"create user payment_app", fmt.Sprintf(`CREATE USER %s WITH PASSWORD '%s'`, pgPaymentUser, m.pgPaymentPass)},
		{"create user faultline_ro", fmt.Sprintf(`CREATE USER %s WITH PASSWORD '%s'`, pgROUser, m.pgROPass)},
		{"revoke public checkout_db", `REVOKE CONNECT ON DATABASE checkout_db FROM PUBLIC`},
		{"revoke public payment_db", `REVOKE CONNECT ON DATABASE payment_db FROM PUBLIC`},
		{"grant checkout_db", fmt.Sprintf(`GRANT ALL PRIVILEGES ON DATABASE checkout_db TO %s`, pgCheckoutUser)},
		{"grant payment_db", fmt.Sprintf(`GRANT ALL PRIVILEGES ON DATABASE payment_db TO %s`, pgPaymentUser)},
		{"grant ro checkout_db", fmt.Sprintf(`GRANT CONNECT ON DATABASE checkout_db TO %s`, pgROUser)},
		{"grant ro payment_db", fmt.Sprintf(`GRANT CONNECT ON DATABASE payment_db TO %s`, pgROUser)},
		{"set faultline_ro read_only", fmt.Sprintf(`ALTER ROLE %s SET default_transaction_read_only = on`, pgROUser)},
		{"set faultline_ro statement_timeout", fmt.Sprintf(`ALTER ROLE %s SET statement_timeout = '5s'`, pgROUser)},
	}
	for _, step := range bootstrap {
		if _, err := adminConn.Exec(ctx, step.sql); err != nil {
			return fmt.Errorf("postgres bootstrap step %q failed: %w", step.label, err)
		}
	}

	grantDefaults := func(dbName, owner string) error {
		dsn, err := replaceDSNDatabase(m.PostgresHostURL, dbName)
		if err != nil {
			return err
		}
		c, err := pgx.Connect(ctx, dsn)
		if err != nil {
			return err
		}
		defer c.Close(ctx)
		stmts := []string{
			fmt.Sprintf(`GRANT USAGE, CREATE ON SCHEMA public TO %s`, owner),
			fmt.Sprintf(`GRANT USAGE ON SCHEMA public TO %s`, pgROUser),
			fmt.Sprintf(`ALTER DEFAULT PRIVILEGES FOR ROLE %s IN SCHEMA public GRANT SELECT ON TABLES TO %s`, owner, pgROUser),
		}
		for _, s := range stmts {
			if _, err := c.Exec(ctx, s); err != nil {
				return err
			}
		}
		return nil
	}
	if err := grantDefaults("checkout_db", pgCheckoutUser); err != nil {
		return fmt.Errorf("grant checkout_db defaults: %w", err)
	}
	if err := grantDefaults("payment_db", pgPaymentUser); err != nil {
		return fmt.Errorf("grant payment_db defaults: %w", err)
	}
	return nil
}

func (m *Manager) startPaymentProvider(ctx context.Context, ref string, topo networkTopology) (string, error) {
	if err := m.ensureImage(ctx, ref); err != nil {
		return "", err
	}
	payPort := nat.Port("8001/tcp")
	hc := BuildHardenedHostConfig(0.5, 256<<20, 128, true, nat.PortMap{
		payPort: {{HostIP: "127.0.0.1", HostPort: ""}},
	})
	primaryNetName := m.internalNetName
	primaryNetID := m.internalNetID
	if !topo.payInternal {
		primaryNetName = m.backendNetName
		primaryNetID = m.backendNetID
	}
	resp, err := m.cli.ContainerCreate(ctx, &container.Config{
		Image: ref,
		Env: []string{
			fmt.Sprintf("PAYMENT_DATABASE_URL=postgresql://%s:%s@postgres:5432/payment_db", pgPaymentUser, m.pgPaymentPass),
			"FAULTLINE_DEMO_MODE=true",
		},
		ExposedPorts: nat.PortSet{payPort: {}},
		Labels:       ResourceLabels(m.runID, "payment-provider"),
	}, hc, &network.NetworkingConfig{
		EndpointsConfig: map[string]*network.EndpointSettings{
			primaryNetName: {NetworkID: primaryNetID, Aliases: []string{"payment-provider"}},
		},
	}, nil, "faultline-"+m.runID+"-payment")
	if err != nil {
		return "", fmt.Errorf("create payment-provider container: %w", err)
	}
	m.paymentContainerID = resp.ID

	if topo.payInternal && topo.payBackend {
		if err := m.cli.NetworkConnect(ctx, m.backendNetID, resp.ID, &network.EndpointSettings{Aliases: []string{"payment-provider"}}); err != nil {
			return "", fmt.Errorf("connect payment-provider to backend network: %w", err)
		}
	}
	if err := m.cli.NetworkConnect(ctx, m.mgmtNetID, resp.ID, &network.EndpointSettings{}); err != nil {
		return "", fmt.Errorf("connect payment-provider to mgmt network: %w", err)
	}
	if err := m.cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		return "", fmt.Errorf("start payment-provider container: %w", err)
	}
	return m.hostPort(ctx, resp.ID, payPort)
}

func (m *Manager) startHTTPProxy(ctx context.Context, ref, alias, component, upstream string, seed int64, controlToken string, rules []httpproxy.FaultRule) (string, error) {
	if err := m.ensureImage(ctx, ref); err != nil {
		return "", err
	}
	rulesBytes, err := json.Marshal(rules)
	if err != nil {
		return "", fmt.Errorf("marshal proxy rules: %w", err)
	}
	ctrlPort := nat.Port("19001/tcp")
	hc := BuildHardenedHostConfig(0.5, 128<<20, 128, true, nat.PortMap{
		ctrlPort: {{HostIP: "127.0.0.1", HostPort: ""}},
	})
	resp, err := m.cli.ContainerCreate(ctx, &container.Config{
		Image: ref,
		Env:   []string{"FAULTLINE_CONTROL_TOKEN=" + controlToken},
		Cmd: []string{
			"-listen", ":8080",
			"-control", ":19001",
			"-control-bind-mgmt",
			"-upstream", upstream,
			"-component", component,
			"-run-id", m.runID,
			"-seed", fmt.Sprintf("%d", seed),
			"-rules", string(rulesBytes),
		},
		ExposedPorts: nat.PortSet{ctrlPort: {}},
		Labels:       ResourceLabels(m.runID, component),
	}, hc, &network.NetworkingConfig{
		EndpointsConfig: map[string]*network.EndpointSettings{
			m.internalNetName: {NetworkID: m.internalNetID, Aliases: []string{alias}},
		},
	}, nil, "faultline-"+m.runID+"-"+alias)
	if err != nil {
		return "", fmt.Errorf("create %s container: %w", alias, err)
	}
	m.paymentProxyContainerID = resp.ID

	if m.backendNetID != "" {
		if err := m.cli.NetworkConnect(ctx, m.backendNetID, resp.ID, &network.EndpointSettings{}); err != nil {
			return "", fmt.Errorf("connect %s to backend network: %w", alias, err)
		}
	}
	if err := m.cli.NetworkConnect(ctx, m.mgmtNetID, resp.ID, &network.EndpointSettings{}); err != nil {
		return "", fmt.Errorf("connect %s to mgmt network: %w", alias, err)
	}
	if err := m.cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		return "", fmt.Errorf("start %s container: %w", alias, err)
	}
	return m.hostPort(ctx, resp.ID, ctrlPort)
}

// PaymentProxyToken returns the per-run bearer token protecting the payment proxy control port.
func (m *Manager) PaymentProxyToken() string {
	return m.paymentProxyToken
}

// PostgresProxyToken returns the per-run bearer token protecting the postgres proxy control port.
func (m *Manager) PostgresProxyToken() string {
	return m.postgresProxyToken
}

func (m *Manager) startPGProxy(ctx context.Context, ref, alias, component, upstream string, seed int64, controlToken string, rules []pgproxy.FaultRule) (string, error) {
	if err := m.ensureImage(ctx, ref); err != nil {
		return "", err
	}
	rulesBytes, err := json.Marshal(rules)
	if err != nil {
		return "", fmt.Errorf("marshal pgproxy rules: %w", err)
	}
	ctrlPort := nat.Port("19002/tcp")
	hc := BuildHardenedHostConfig(0.5, 128<<20, 128, true, nat.PortMap{
		ctrlPort: {{HostIP: "127.0.0.1", HostPort: ""}},
	})
	resp, err := m.cli.ContainerCreate(ctx, &container.Config{
		Image: ref,
		Env:   []string{"FAULTLINE_CONTROL_TOKEN=" + controlToken},
		Cmd: []string{
			"-listen", ":5432",
			"-control", ":19002",
			"-control-bind-mgmt",
			"-start-disarmed",
			"-upstream", upstream,
			"-component", component,
			"-run-id", m.runID,
			"-seed", fmt.Sprintf("%d", seed),
			"-rules", string(rulesBytes),
		},
		ExposedPorts: nat.PortSet{ctrlPort: {}},
		Labels:       ResourceLabels(m.runID, component),
	}, hc, &network.NetworkingConfig{
		EndpointsConfig: map[string]*network.EndpointSettings{
			m.internalNetName: {NetworkID: m.internalNetID, Aliases: []string{alias}},
		},
	}, nil, "faultline-"+m.runID+"-"+alias)
	if err != nil {
		return "", fmt.Errorf("create %s container: %w", alias, err)
	}
	m.postgresProxyContainerID = resp.ID

	if m.backendNetID != "" {
		if err := m.cli.NetworkConnect(ctx, m.backendNetID, resp.ID, &network.EndpointSettings{}); err != nil {
			return "", fmt.Errorf("connect %s to backend network: %w", alias, err)
		}
	}
	if err := m.cli.NetworkConnect(ctx, m.mgmtNetID, resp.ID, &network.EndpointSettings{}); err != nil {
		return "", fmt.Errorf("connect %s to mgmt network: %w", alias, err)
	}
	if err := m.cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		return "", fmt.Errorf("start %s container: %w", alias, err)
	}
	return m.hostPort(ctx, resp.ID, ctrlPort)
}

// ArmPostgresProxy enables fault matching on the PostgreSQL proxy strictly after app startup/readiness.
func (m *Manager) ArmPostgresProxy(ctx context.Context) error {
	if m.PostgresProxyControlURL == "" {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.PostgresProxyControlURL+"/arm", nil)
	if err != nil {
		return err
	}
	if m.postgresProxyToken != "" {
		req.Header.Set("Authorization", "Bearer "+m.postgresProxyToken)
	}
	hc := &http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("arm postgres proxy: %w", err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("arm postgres proxy: status %d", resp.StatusCode)
	}
	return nil
}

// AppImageDigest returns the immutable repo digest (or image ID) of the running target image.
func (m *Manager) AppImageDigest(ctx context.Context, imageRef string) string {
	info, err := m.cli.ImageInspect(ctx, imageRef)
	if err != nil {
		return ""
	}
	if len(info.RepoDigests) > 0 {
		return info.RepoDigests[0]
	}
	return info.ID
}

// FetchPaymentProxyEvents retrieves redacted monotonic events from the payment proxy control port.
func (m *Manager) FetchPaymentProxyEvents(ctx context.Context) ([]domain.Event, error) {
	return fetchProxyEvents(ctx, m.PaymentProxyControlURL, m.paymentProxyToken)
}

// FetchPostgresProxyEvents retrieves redacted monotonic events from the postgres proxy control port.
func (m *Manager) FetchPostgresProxyEvents(ctx context.Context) ([]domain.Event, error) {
	return fetchProxyEvents(ctx, m.PostgresProxyControlURL, m.postgresProxyToken)
}

func fetchProxyEvents(ctx context.Context, baseURL, token string) ([]domain.Event, error) {
	if baseURL == "" {
		return nil, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/events", nil)
	if err != nil {
		return nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	hc := &http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch proxy events: status %d", resp.StatusCode)
	}
	var events []domain.Event
	if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(&events); err != nil {
		return nil, err
	}
	return events, nil
}

func newRandomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func replaceDSNDatabase(dsn, dbName string) (string, error) {
	u, err := url.Parse(dsn)
	if err != nil {
		return "", fmt.Errorf("parse postgres DSN: %w", err)
	}
	u.Path = "/" + dbName
	return u.String(), nil
}

func (m *Manager) startApp(ctx context.Context, cfg *config.Config, env []string, memBytes int64, ociRuntime string) error {
	if err := m.ensureImage(ctx, cfg.Project.Application.Image); err != nil {
		return err
	}
	hc := BuildHardenedHostConfigWithRuntime(cfg.Sandbox.CPULimit, memBytes, int64(cfg.Sandbox.PIDsLimit), true, nil, ociRuntime)
	resp, err := m.cli.ContainerCreate(ctx, &container.Config{
		Image:  cfg.Project.Application.Image,
		Env:    env,
		Labels: ResourceLabels(m.runID, "app"),
	}, hc, &network.NetworkingConfig{
		EndpointsConfig: map[string]*network.EndpointSettings{
			m.internalNetName: {NetworkID: m.internalNetID, Aliases: []string{"app"}},
		},
	}, nil, "faultline-"+m.runID+"-app")
	if err != nil {
		return fmt.Errorf("create app container: %w", err)
	}
	m.appContainerID = resp.ID
	return m.StartApp(ctx)
}

func (m *Manager) startRelay(ctx context.Context, ref, targetAddr string) (string, error) {
	if err := m.ensureImage(ctx, ref); err != nil {
		return "", err
	}
	relayPort := nat.Port("18000/tcp")
	hc := BuildHardenedHostConfig(0.25, 64<<20, 64, true, nat.PortMap{
		relayPort: {{HostIP: "127.0.0.1", HostPort: ""}},
	})
	resp, err := m.cli.ContainerCreate(ctx, &container.Config{
		Image:        ref,
		Cmd:          []string{"-listen", ":18000", "-target", targetAddr},
		ExposedPorts: nat.PortSet{relayPort: {}},
		Labels:       ResourceLabels(m.runID, "relay"),
	}, hc, &network.NetworkingConfig{
		EndpointsConfig: map[string]*network.EndpointSettings{
			m.internalNetName: {NetworkID: m.internalNetID, Aliases: []string{"netrelay"}},
		},
	}, nil, "faultline-"+m.runID+"-relay")
	if err != nil {
		return "", fmt.Errorf("create netrelay container: %w", err)
	}
	m.relayContainerID = resp.ID

	if err := m.cli.NetworkConnect(ctx, m.mgmtNetID, resp.ID, &network.EndpointSettings{}); err != nil {
		return "", fmt.Errorf("connect netrelay to mgmt network: %w", err)
	}
	if err := m.cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		return "", fmt.Errorf("start netrelay container: %w", err)
	}
	return m.hostPort(ctx, resp.ID, relayPort)
}

func (m *Manager) hostPort(ctx context.Context, containerID string, port nat.Port) (string, error) {
	info, err := m.cli.ContainerInspect(ctx, containerID)
	if err != nil {
		return "", fmt.Errorf("inspect container %s: %w", containerID, err)
	}
	bindings := info.NetworkSettings.Ports[port]
	if len(bindings) == 0 || bindings[0].HostPort == "" {
		return "", fmt.Errorf("container %s has no published host port for %s", containerID, port)
	}
	return bindings[0].HostPort, nil
}

// StartApp starts the target application container.
func (m *Manager) StartApp(ctx context.Context) error {
	return m.cli.ContainerStart(ctx, m.appContainerID, container.StartOptions{})
}

// StopApp gracefully stops the target application container (SIGTERM + timeout).
func (m *Manager) StopApp(ctx context.Context) error {
	return m.StopAppWithTimeout(ctx, 10*time.Second)
}

// StopAppWithTimeout gracefully stops the target application container with a bounded SIGTERM drain deadline.
func (m *Manager) StopAppWithTimeout(ctx context.Context, timeout time.Duration) error {
	secs := int(math.Ceil(timeout.Seconds()))
	if timeout > 0 && secs < 1 {
		secs = 1
	}
	if secs < 0 {
		secs = 0
	}
	return m.cli.ContainerStop(ctx, m.appContainerID, container.StopOptions{Timeout: &secs})
}

// KillApp forcefully terminates the target application container (SIGKILL).
func (m *Manager) KillApp(ctx context.Context) error {
	return m.cli.ContainerKill(ctx, m.appContainerID, "SIGKILL")
}

// RestartApp restarts the target application container.
func (m *Manager) RestartApp(ctx context.Context) error {
	timeout := 10
	return m.cli.ContainerRestart(ctx, m.appContainerID, container.StopOptions{Timeout: &timeout})
}

// WaitReady waits until the target app readiness endpoint returns HTTP 200 via the isolated relay.
func (m *Manager) WaitReady(ctx context.Context) error {
	return waitHTTPReady(ctx, m.AppBaseURL+m.readinessPath, "", m.startupLimit)
}

// CheckReady executes a single bounded readiness probe without following redirects.
func (m *Manager) CheckReady(ctx context.Context) bool {
	if m.AppBaseURL == "" {
		return false
	}
	hc := m.readyClient
	if hc == nil {
		hc = &http.Client{
			Timeout:       1 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.AppBaseURL+m.readinessPath, nil)
	if err != nil {
		return false
	}
	resp, err := hc.Do(req)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// InspectAppState captures the target app container state (including ExitCode and OOMKilled)
// right after termination, before a restart resets Docker state fields.
func (m *Manager) InspectAppState(ctx context.Context) (domain.ContainerState, bool) {
	if m.appContainerID == "" {
		return domain.ContainerState{}, false
	}
	info, err := m.cli.ContainerInspect(ctx, m.appContainerID)
	if err != nil {
		return domain.ContainerState{}, false
	}
	cs := domain.ContainerState{
		Name: strings.TrimPrefix(info.Name, "/"),
		Role: "app",
	}
	if info.State != nil {
		cs.Status = info.State.Status
		cs.ExitCode = info.State.ExitCode
		cs.OOMKilled = info.State.OOMKilled
	}
	return cs, true
}

// InspectContainers returns runtime states (including OOMKilled) for all managed run containers.
func (m *Manager) InspectContainers(ctx context.Context) []domain.ContainerState {
	ids := []struct {
		id   string
		role string
	}{
		{m.pgContainerID, "postgres"},
		{m.postgresProxyContainerID, "postgres-proxy"},
		{m.paymentContainerID, "payment-provider"},
		{m.paymentProxyContainerID, "payment-proxy"},
		{m.appContainerID, "app"},
		{m.relayContainerID, "relay"},
	}
	out := make([]domain.ContainerState, 0, len(ids))
	for _, entry := range ids {
		if entry.id == "" {
			continue
		}
		info, err := m.cli.ContainerInspect(ctx, entry.id)
		if err != nil {
			continue
		}
		cs := domain.ContainerState{
			Name: strings.TrimPrefix(info.Name, "/"),
			Role: entry.role,
		}
		if info.State != nil {
			cs.Status = info.State.Status
			cs.ExitCode = info.State.ExitCode
			cs.OOMKilled = info.State.OOMKilled
		}
		out = append(out, cs)
	}
	return out
}

func waitHTTPReady(ctx context.Context, rawURL, bearerToken string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	hc := &http.Client{
		Timeout: 2 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	var lastErr error
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return err
		}
		if bearerToken != "" {
			req.Header.Set("Authorization", "Bearer "+bearerToken)
		}
		resp, err := hc.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			lastErr = fmt.Errorf("status %d", resp.StatusCode)
		} else {
			lastErr = err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s not ready within %s: %w", rawURL, timeout, lastErr)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// CleanupRun removes all containers and networks labeled with the given runID.
func CleanupRun(ctx context.Context, cli *client.Client, runID string) error {
	return cleanupByFilters(ctx, cli, filters.NewArgs(
		filters.Arg("label", LabelManaged+"=true"),
		filters.Arg("label", LabelRunID+"="+runID),
	))
}

// CleanupAllManaged removes all containers and networks labeled faultline.managed=true.
// Named persistent volumes (e.g. Compose pgdata) are preserved intentionally.
func CleanupAllManaged(ctx context.Context, cli *client.Client) error {
	return cleanupByFilters(ctx, cli, filters.NewArgs(
		filters.Arg("label", LabelManaged+"=true"),
	))
}

func cleanupByFilters(ctx context.Context, cli *client.Client, f filters.Args) error {
	var errs []error
	containers, err := cli.ContainerList(ctx, container.ListOptions{All: true, Filters: f})
	if err != nil {
		errs = append(errs, fmt.Errorf("list containers: %w", err))
	} else {
		for _, c := range containers {
			if err := cli.ContainerRemove(ctx, c.ID, container.RemoveOptions{Force: true, RemoveVolumes: true}); err != nil {
				errs = append(errs, fmt.Errorf("remove container %s: %w", c.ID[:min(12, len(c.ID))], err))
			}
		}
	}

	nets, err := cli.NetworkList(ctx, network.ListOptions{Filters: f})
	if err != nil {
		errs = append(errs, fmt.Errorf("list networks: %w", err))
	} else {
		for _, n := range nets {
			if err := cli.NetworkRemove(ctx, n.ID); err != nil {
				errs = append(errs, fmt.Errorf("remove network %s: %w", n.Name, err))
			}
		}
	}
	return errors.Join(errs...)
}
