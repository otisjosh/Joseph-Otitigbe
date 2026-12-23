package digitalocean

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const appSpecPath = "app.staging.yaml.example"

var (
	digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	uuidPattern   = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

type appSpec struct {
	Name      string           `yaml:"name"`
	Region    string           `yaml:"region"`
	VPC       vpcSpec          `yaml:"vpc"`
	Databases []map[string]any `yaml:"databases"`
	Services  []component      `yaml:"services"`
	Jobs      []job            `yaml:"jobs"`
}

type vpcSpec struct {
	ID string `yaml:"id"`
}

type imageSpec struct {
	RegistryType string `yaml:"registry_type"`
	Repository   string `yaml:"repository"`
	Tag          string `yaml:"tag"`
	Digest       string `yaml:"digest"`
}

type envVar struct {
	Key   string `yaml:"key"`
	Value string `yaml:"value"`
	Scope string `yaml:"scope"`
	Type  string `yaml:"type"`
}

type healthCheck struct {
	HTTPPath string `yaml:"http_path"`
	Port     int    `yaml:"port"`
}

type termination struct {
	DrainSeconds       int `yaml:"drain_seconds"`
	GracePeriodSeconds int `yaml:"grace_period_seconds"`
}

type component struct {
	Name                string      `yaml:"name"`
	Image               imageSpec   `yaml:"image"`
	HTTPPort            int         `yaml:"http_port"`
	Protocol            string      `yaml:"protocol"`
	InstanceCount       int         `yaml:"instance_count"`
	InstanceSizeSlug    string      `yaml:"instance_size_slug"`
	HealthCheck         healthCheck `yaml:"health_check"`
	LivenessHealthCheck healthCheck `yaml:"liveness_health_check"`
	Termination         termination `yaml:"termination"`
	Envs                []envVar    `yaml:"envs"`
}

type schedule struct {
	Cron     string `yaml:"cron"`
	TimeZone string `yaml:"time_zone"`
}

type job struct {
	Name          string    `yaml:"name"`
	Kind          string    `yaml:"kind"`
	Image         imageSpec `yaml:"image"`
	RunCommand    string    `yaml:"run_command"`
	InstanceCount int       `yaml:"instance_count"`
	Schedule      schedule  `yaml:"schedule"`
	Envs          []envVar  `yaml:"envs"`
}

func loadAppSpec(t *testing.T) appSpec {
	t.Helper()
	raw, err := os.ReadFile(appSpecPath)
	if err != nil {
		t.Fatalf("read %s: %v", appSpecPath, err)
	}
	var spec appSpec
	if err := yaml.Unmarshal(raw, &spec); err != nil {
		t.Fatalf("parse %s: %v", appSpecPath, err)
	}
	return spec
}

func TestStagingAppSpecContract(t *testing.T) {
	spec := loadAppSpec(t)
	if err := validateAppSpec(spec); err != nil {
		t.Fatalf("staging app spec is invalid: %v", err)
	}
}

func TestValidatorRejectsUnsafeChanges(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*appSpec)
		want   string
	}{
		{
			name: "mutable image tag",
			mutate: func(spec *appSpec) {
				spec.Services[0].Image.Tag = "latest"
			},
			want: "mutable tag",
		},
		{
			name: "different job digest",
			mutate: func(spec *appSpec) {
				spec.Jobs[0].Image.Digest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
			},
			want: "same image digest",
		},
		{
			name: "bootstrap credential in runtime",
			mutate: func(spec *appSpec) {
				spec.Services[0].Envs = append(spec.Services[0].Envs, envVar{
					Key: "ATLAS_BOOTSTRAP_DATABASE_URL", Value: "<bootstrap-url>", Scope: "RUN_TIME", Type: "SECRET",
				})
			},
			want: "bootstrap",
		},
		{
			name: "HTTPS enforcement enabled",
			mutate: func(spec *appSpec) {
				setEnv(spec.Services[0].Envs, "ATLAS_REQUIRE_HTTPS", "true")
			},
			want: "ATLAS_REQUIRE_HTTPS",
		},
		{
			name: "TLS verification weakened",
			mutate: func(spec *appSpec) {
				setEnv(spec.Services[0].Envs, "ATLAS_DATABASE_SSL_MODE", "disable")
			},
			want: "verify-full",
		},
		{
			name: "migration job missing",
			mutate: func(spec *appSpec) {
				spec.Jobs[0].Name = "not-migrate"
			},
			want: "migration",
		},
		{
			name: "retention schedule missing",
			mutate: func(spec *appSpec) {
				spec.Jobs[1].Schedule = schedule{}
			},
			want: "schedule",
		},
		{
			name: "committed secret value",
			mutate: func(spec *appSpec) {
				setEnv(spec.Services[0].Envs, "DATABASE_URL", "postgres://runtime:secret@db/atlas")
			},
			want: "placeholder",
		},
		{
			name: "missing CA certificate",
			mutate: func(spec *appSpec) {
				spec.Services[0].Envs = removeEnv(spec.Services[0].Envs, "ATLAS_DATABASE_CA_CERT")
			},
			want: "ATLAS_DATABASE_CA_CERT",
		},
		{
			name: "App Platform database attachment",
			mutate: func(spec *appSpec) {
				spec.Databases = []map[string]any{{"name": "atlas-db"}}
			},
			want: "databases",
		},
		{
			name: "trusted proxy configured",
			mutate: func(spec *appSpec) {
				spec.Services[0].Envs = append(spec.Services[0].Envs, envVar{
					Key: "ATLAS_TRUSTED_PROXY_CIDRS", Value: "10.0.0.0/8", Scope: "RUN_TIME", Type: "GENERAL",
				})
			},
			want: "ATLAS_TRUSTED_PROXY_CIDRS",
		},
		{
			name: "public metrics listener",
			mutate: func(spec *appSpec) {
				spec.Services[0].Envs = append(spec.Services[0].Envs, envVar{
					Key: "ATLAS_METRICS_ADDR", Value: "0.0.0.0:9090", Scope: "RUN_TIME", Type: "GENERAL",
				})
			},
			want: "ATLAS_METRICS_ADDR",
		},
		{
			name: "unbounded pool",
			mutate: func(spec *appSpec) {
				setEnv(spec.Services[0].Envs, "ATLAS_DB_POOL_MAX_CONNS", "99")
			},
			want: "ATLAS_DB_POOL_MAX_CONNS",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			spec := loadAppSpec(t)
			test.mutate(&spec)
			err := validateAppSpec(spec)
			if err == nil {
				t.Fatal("validator accepted an unsafe app spec")
			}
			if !strings.Contains(err.Error(), test.want) {
				t.Fatalf("validation error = %q, want substring %q", err, test.want)
			}
		})
	}
}

func validateAppSpec(spec appSpec) error {
	if spec.Name != "atlas-staging" {
		return fmt.Errorf("name must be atlas-staging")
	}
	if spec.Region != "nyc" {
		return fmt.Errorf("region must be nyc")
	}
	if !uuidPattern.MatchString(spec.VPC.ID) {
		return fmt.Errorf("vpc.id must be a UUID")
	}
	if len(spec.Databases) != 0 {
		return fmt.Errorf("databases must be absent; Atlas needs explicit per-role database URLs, not App Platform database bindings")
	}
	if len(spec.Services) != 1 {
		return fmt.Errorf("exactly one web service is required")
	}
	if len(spec.Jobs) != 2 {
		return fmt.Errorf("exactly two jobs are required")
	}

	service := spec.Services[0]
	if service.Name != "atlas" {
		return fmt.Errorf("service name must be atlas")
	}
	if service.HTTPPort != 8080 {
		return fmt.Errorf("http_port must be 8080")
	}
	if service.Protocol != "HTTP" {
		return fmt.Errorf("protocol must be HTTP")
	}
	if service.InstanceCount != 1 {
		return fmt.Errorf("instance_count must be 1")
	}
	if service.InstanceSizeSlug == "" {
		return fmt.Errorf("web service instance_size_slug is required")
	}
	if service.Termination.DrainSeconds <= 0 {
		return fmt.Errorf("termination drain_seconds must be positive")
	}
	if service.HealthCheck.HTTPPath != "/readyz" {
		return fmt.Errorf("readiness health check must use /readyz")
	}
	if service.LivenessHealthCheck.HTTPPath != "/healthz" {
		return fmt.Errorf("liveness health check must use /healthz")
	}
	if service.HealthCheck.Port != 8080 || service.LivenessHealthCheck.Port != 8080 {
		return fmt.Errorf("health checks must use port 8080")
	}
	if service.Termination.GracePeriodSeconds < 10 {
		return fmt.Errorf("termination grace period must allow Atlas to drain for at least 10 seconds")
	}
	if err := validateImage(service.Image); err != nil {
		return fmt.Errorf("web service image: %w", err)
	}

	runtimeEnvs := envMap(service.Envs)
	if err := requireEnv(runtimeEnvs, "DATABASE_URL", "SECRET", ""); err != nil {
		return err
	}
	if err := requireEnv(runtimeEnvs, "ATLAS_DATABASE_CA_CERT", "SECRET", ""); err != nil {
		return err
	}
	if err := requireEnv(runtimeEnvs, "ATLAS_DATABASE_SSL_MODE", "GENERAL", "verify-full"); err != nil {
		return err
	}
	if err := requireEnv(runtimeEnvs, "ATLAS_DATABASE_NAME", "GENERAL", "atlas"); err != nil {
		return err
	}
	for key, value := range map[string]string{
		"ATLAS_RUNTIME_ROLE":                "atlas_runtime",
		"ATLAS_MIGRATION_ROLE":              "atlas_migrator",
		"ATLAS_BOOTSTRAP_ROLE":              "doadmin",
		"ATLAS_MAINTENANCE_ROLE":            "atlas_maintenance",
		"ATLAS_ADDR":                        "0.0.0.0:8080",
		"ATLAS_REQUIRE_HTTPS":               "false",
		"ATLAS_DB_POOL_MAX_CONNS":           "5",
		"ATLAS_DB_POOL_MIN_CONNS":           "0",
		"ATLAS_DB_POOL_MAX_CONN_LIFETIME":   "30m",
		"ATLAS_DB_POOL_MAX_CONN_IDLE_TIME":  "2m",
		"ATLAS_DB_POOL_HEALTH_CHECK_PERIOD": "30s",
		"ATLAS_DB_CONNECT_TIMEOUT":          "5s",
		"ATLAS_WEBHOOK_POLL_INTERVAL":       "1s",
		"ATLAS_WEBHOOK_SHUTDOWN_TIMEOUT":    "10s",
		"ATLAS_WEBHOOK_LEASE_DURATION":      "5m",
	} {
		if err := requireEnv(runtimeEnvs, key, "GENERAL", value); err != nil {
			return err
		}
	}
	if _, ok := runtimeEnvs["ATLAS_TRUSTED_PROXY_CIDRS"]; ok {
		return fmt.Errorf("ATLAS_TRUSTED_PROXY_CIDRS must remain unset until App Platform proxy behavior is verified")
	}
	if _, ok := runtimeEnvs["ATLAS_METRICS_ADDR"]; ok {
		return fmt.Errorf("ATLAS_METRICS_ADDR must not be configured on the public App Platform service")
	}
	if err := rejectEnv(runtimeEnvs, "ATLAS_MIGRATION_DATABASE_URL", "ATLAS_MAINTENANCE_DATABASE_URL"); err != nil {
		return err
	}

	migration := findJob(spec.Jobs, "migrate")
	if migration == nil {
		return fmt.Errorf("migration job is required")
	}
	if migration.Kind != "PRE_DEPLOY" {
		return fmt.Errorf("migration job kind must be PRE_DEPLOY")
	}
	if migration.InstanceCount != 1 {
		return fmt.Errorf("migration job instance_count must be 1")
	}
	if migration.RunCommand != "/atlas migrate" {
		return fmt.Errorf("migration job command must be /atlas migrate")
	}
	if err := validateImage(migration.Image); err != nil {
		return fmt.Errorf("migration job image: %w", err)
	}
	migrationEnvs := envMap(migration.Envs)
	if err := requireEnv(migrationEnvs, "ATLAS_MIGRATION_DATABASE_URL", "SECRET", ""); err != nil {
		return err
	}
	if err := requireEnv(migrationEnvs, "ATLAS_DATABASE_CA_CERT", "SECRET", ""); err != nil {
		return err
	}
	if err := requireEnv(migrationEnvs, "ATLAS_DATABASE_SSL_MODE", "GENERAL", "verify-full"); err != nil {
		return err
	}
	if err := requireEnv(migrationEnvs, "ATLAS_DATABASE_NAME", "GENERAL", "atlas"); err != nil {
		return err
	}
	for key, value := range map[string]string{
		"ATLAS_MIGRATION_ROLE":              "atlas_migrator",
		"ATLAS_RUNTIME_ROLE":                "atlas_runtime",
		"ATLAS_BOOTSTRAP_ROLE":              "doadmin",
		"ATLAS_MAINTENANCE_ROLE":            "atlas_maintenance",
		"ATLAS_MIGRATION_TIMEOUT":           "10m",
		"ATLAS_MIGRATION_LOCK_TIMEOUT":      "30s",
		"ATLAS_MIGRATION_STATEMENT_TIMEOUT": "10m",
		"ATLAS_DB_POOL_MAX_CONNS":           "5",
		"ATLAS_DB_POOL_MIN_CONNS":           "0",
		"ATLAS_DB_POOL_MAX_CONN_LIFETIME":   "30m",
		"ATLAS_DB_POOL_MAX_CONN_IDLE_TIME":  "2m",
		"ATLAS_DB_POOL_HEALTH_CHECK_PERIOD": "30s",
		"ATLAS_DB_CONNECT_TIMEOUT":          "5s",
	} {
		if err := requireEnv(migrationEnvs, key, "GENERAL", value); err != nil {
			return err
		}
	}
	if err := rejectEnv(migrationEnvs, "DATABASE_URL", "ATLAS_MAINTENANCE_DATABASE_URL"); err != nil {
		return err
	}

	retention := findJob(spec.Jobs, "webhook-retention")
	if retention == nil {
		return fmt.Errorf("webhook-retention job is required")
	}
	if retention.Kind != "SCHEDULED" {
		return fmt.Errorf("webhook-retention job kind must be SCHEDULED")
	}
	if retention.InstanceCount != 1 {
		return fmt.Errorf("webhook-retention job instance_count must be 1")
	}
	if retention.RunCommand != "/atlas webhook-retention" {
		return fmt.Errorf("webhook-retention command must be /atlas webhook-retention")
	}
	if retention.Schedule.Cron != "0 3 * * *" || retention.Schedule.TimeZone != "UTC" {
		return fmt.Errorf("webhook-retention schedule must be 0 3 * * * in UTC")
	}
	if err := validateImage(retention.Image); err != nil {
		return fmt.Errorf("webhook-retention job image: %w", err)
	}
	retentionEnvs := envMap(retention.Envs)
	if err := requireEnv(retentionEnvs, "ATLAS_MAINTENANCE_DATABASE_URL", "SECRET", ""); err != nil {
		return err
	}
	if err := requireEnv(retentionEnvs, "ATLAS_DATABASE_CA_CERT", "SECRET", ""); err != nil {
		return err
	}
	if err := requireEnv(retentionEnvs, "ATLAS_DATABASE_SSL_MODE", "GENERAL", "verify-full"); err != nil {
		return err
	}
	if err := requireEnv(retentionEnvs, "ATLAS_DATABASE_NAME", "GENERAL", "atlas"); err != nil {
		return err
	}
	for key, value := range map[string]string{
		"ATLAS_MAINTENANCE_ROLE":              "atlas_maintenance",
		"ATLAS_RUNTIME_ROLE":                  "atlas_runtime",
		"ATLAS_MIGRATION_ROLE":                "atlas_migrator",
		"ATLAS_BOOTSTRAP_ROLE":                "doadmin",
		"ATLAS_WEBHOOK_RETENTION_BATCH_SIZE":  "500",
		"ATLAS_WEBHOOK_RETENTION_MAX_BATCHES": "100",
		"ATLAS_WEBHOOK_RETENTION_TIMEOUT":     "5m",
		"ATLAS_DB_POOL_MAX_CONNS":             "5",
		"ATLAS_DB_POOL_MIN_CONNS":             "0",
		"ATLAS_DB_POOL_MAX_CONN_LIFETIME":     "30m",
		"ATLAS_DB_POOL_MAX_CONN_IDLE_TIME":    "2m",
		"ATLAS_DB_POOL_HEALTH_CHECK_PERIOD":   "30s",
		"ATLAS_DB_CONNECT_TIMEOUT":            "5s",
	} {
		if err := requireEnv(retentionEnvs, key, "GENERAL", value); err != nil {
			return err
		}
	}
	if err := rejectEnv(retentionEnvs, "DATABASE_URL", "ATLAS_MIGRATION_DATABASE_URL"); err != nil {
		return err
	}

	for _, envs := range [][]envVar{service.Envs, migration.Envs, retention.Envs} {
		if err := rejectBootstrapAndSecrets(envs); err != nil {
			return err
		}
	}

	if service.Image.Digest != migration.Image.Digest || service.Image.Digest != retention.Image.Digest {
		return fmt.Errorf("web, migration, and retention components must use the same image digest")
	}
	if migration.Image.Repository != service.Image.Repository || retention.Image.Repository != service.Image.Repository {
		return fmt.Errorf("web, migration, and retention components must use the same DOCR repository")
	}
	return nil
}

func validateImage(image imageSpec) error {
	if image.RegistryType != "DOCR" {
		return fmt.Errorf("registry_type must be DOCR")
	}
	if strings.TrimSpace(image.Repository) == "" {
		return fmt.Errorf("repository is required")
	}
	if image.Tag != "" {
		return fmt.Errorf("mutable tag %q is not allowed; use an immutable digest", image.Tag)
	}
	if !digestPattern.MatchString(image.Digest) {
		return fmt.Errorf("digest must be a SHA-256 digest")
	}
	return nil
}

func envMap(envs []envVar) map[string]envVar {
	result := make(map[string]envVar, len(envs))
	for _, env := range envs {
		result[env.Key] = env
	}
	return result
}

func requireEnv(envs map[string]envVar, key, wantType, wantValue string) error {
	env, ok := envs[key]
	if !ok {
		return fmt.Errorf("%s is required", key)
	}
	if env.Scope != "RUN_TIME" {
		return fmt.Errorf("%s scope must be RUN_TIME", key)
	}
	if env.Type != wantType {
		return fmt.Errorf("%s type must be %s", key, wantType)
	}
	if wantValue != "" && env.Value != wantValue {
		return fmt.Errorf("%s must be %s", key, wantValue)
	}
	if wantType == "SECRET" && !placeholderValue(env.Value) {
		return fmt.Errorf("%s must use a committed placeholder, not an actual secret", key)
	}
	return nil
}

func rejectEnv(envs map[string]envVar, keys ...string) error {
	for _, key := range keys {
		if _, ok := envs[key]; ok {
			return fmt.Errorf("%s must not be present in this component", key)
		}
	}
	return nil
}

func rejectBootstrapAndSecrets(envs []envVar) error {
	for _, env := range envs {
		switch env.Key {
		case "ATLAS_BOOTSTRAP_DATABASE_URL", "ATLAS_BOOTSTRAP_PASSWORD", "ATLAS_PROVISION_MODE":
			return fmt.Errorf("bootstrap credential %s must not be present in a normal application component", env.Key)
		case "ATLAS_MIGRATION_PASSWORD", "ATLAS_RUNTIME_PASSWORD", "ATLAS_MAINTENANCE_PASSWORD", "PGPASSWORD":
			return fmt.Errorf("password variable %s must not be committed; use the role-scoped database URL", env.Key)
		}
		if env.Type == "SECRET" && !placeholderValue(env.Value) {
			return fmt.Errorf("%s must use a committed placeholder, not an actual secret", env.Key)
		}
		if env.Type == "GENERAL" && (strings.Contains(env.Value, "postgres://") || strings.Contains(env.Value, "postgresql://") || strings.Contains(env.Value, "BEGIN CERTIFICATE")) {
			return fmt.Errorf("%s must not contain a connection URL or certificate", env.Key)
		}
	}
	return nil
}

func placeholderValue(value string) bool {
	return strings.HasPrefix(value, "<") && strings.HasSuffix(value, ">")
}

func findJob(jobs []job, name string) *job {
	for i := range jobs {
		if jobs[i].Name == name {
			return &jobs[i]
		}
	}
	return nil
}

func setEnv(envs []envVar, key, value string) {
	for i := range envs {
		if envs[i].Key == key {
			envs[i].Value = value
			return
		}
	}
}

func removeEnv(envs []envVar, key string) []envVar {
	result := envs[:0]
	for _, env := range envs {
		if env.Key != key {
			result = append(result, env)
		}
	}
	return result
}
