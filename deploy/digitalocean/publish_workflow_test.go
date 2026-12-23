package digitalocean

import (
	"bytes"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const publishWorkflowPath = "../../.github/workflows/publish-image.yml"

type publishWorkflow struct {
	Name        string            `yaml:"name"`
	Permissions map[string]string `yaml:"permissions"`
	Concurrency struct {
		Group            string `yaml:"group"`
		CancelInProgress bool   `yaml:"cancel-in-progress"`
	} `yaml:"concurrency"`
	Jobs map[string]publishJob `yaml:"jobs"`
}

type publishJob struct {
	If          string            `yaml:"if"`
	Permissions map[string]string `yaml:"permissions"`
	Env         map[string]string `yaml:"env"`
	Steps       []publishStep     `yaml:"steps"`
}

type publishStep struct {
	Name string            `yaml:"name"`
	If   string            `yaml:"if"`
	Uses string            `yaml:"uses"`
	Run  string            `yaml:"run"`
	With map[string]any    `yaml:"with"`
	Env  map[string]string `yaml:"env"`
}

func loadPublishWorkflow(t *testing.T) (publishWorkflow, map[string]any) {
	t.Helper()
	raw, err := os.ReadFile(publishWorkflowPath)
	if err != nil {
		t.Fatalf("read %s: %v", publishWorkflowPath, err)
	}
	var workflow publishWorkflow
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatalf("parse %s: %v", publishWorkflowPath, err)
	}
	var document map[string]any
	if err := yaml.Unmarshal(raw, &document); err != nil {
		t.Fatalf("parse %s as document: %v", publishWorkflowPath, err)
	}
	return workflow, document
}

func TestPublishWorkflowContract(t *testing.T) {
	workflow, document := loadPublishWorkflow(t)

	if workflow.Name != "Publish Atlas Image" {
		t.Fatalf("workflow name = %q", workflow.Name)
	}

	on, ok := document["on"].(map[string]any)
	if !ok {
		t.Fatal("workflow must define on")
	}
	if len(on) != 1 {
		t.Fatalf("workflow must have exactly one trigger, got %d", len(on))
	}
	workflowRun, ok := on["workflow_run"].(map[string]any)
	if !ok {
		t.Fatal("workflow must be triggered by workflow_run")
	}
	requireStringList(t, workflowRun["workflows"], []string{"Go CI"})
	requireStringList(t, workflowRun["types"], []string{"completed"})
	requireStringList(t, workflowRun["branches"], []string{"main"})

	if len(workflow.Permissions) != 1 || workflow.Permissions["contents"] != "read" {
		t.Fatalf("top-level permissions = %#v, want only contents: read", workflow.Permissions)
	}
	if !strings.Contains(workflow.Concurrency.Group, "github.event.workflow_run.head_sha") {
		t.Fatalf("concurrency group must be scoped to the validated commit: %q", workflow.Concurrency.Group)
	}
	if workflow.Concurrency.CancelInProgress {
		t.Fatal("publishing must not cancel an in-progress image publish")
	}

	job, ok := workflow.Jobs["publish"]
	if !ok {
		t.Fatal("publish job is required")
	}
	for _, condition := range []string{
		"github.event.workflow_run.conclusion == 'success'",
		"github.event.workflow_run.event == 'push'",
		"github.event.workflow_run.head_branch == 'main'",
		"github.event.workflow_run.head_repository.full_name == github.repository",
	} {
		if !strings.Contains(job.If, condition) {
			t.Fatalf("publish job condition does not contain %q: %q", condition, job.If)
		}
	}
	if len(job.Permissions) != 0 {
		t.Fatalf("publish job must not add permissions: %#v", job.Permissions)
	}

	for key, want := range map[string]string{
		"SOURCE_SHA":         "${{ github.event.workflow_run.head_sha }}",
		"DOCR_REGISTRY_HOST": "registry.digitalocean.com",
		"DOCR_REGISTRY_NAME": "${{ vars.DOCR_REGISTRY_NAME }}",
		"DOCR_REPOSITORY":    "${{ vars.DOCR_REPOSITORY }}",
		"IMAGE_REPOSITORY":   "registry.digitalocean.com/${{ vars.DOCR_REGISTRY_NAME }}/${{ vars.DOCR_REPOSITORY }}",
		"IMAGE_TAG":          "${{ github.event.workflow_run.head_sha }}",
		"IMAGE_REF":          "registry.digitalocean.com/${{ vars.DOCR_REGISTRY_NAME }}/${{ vars.DOCR_REPOSITORY }}:${{ github.event.workflow_run.head_sha }}",
	} {
		if job.Env[key] != want {
			t.Fatalf("job env %s = %q, want %q", key, job.Env[key], want)
		}
	}

	checkout := findPublishStep(t, job.Steps, "")
	if !strings.HasPrefix(checkout.Uses, "actions/checkout@") {
		t.Fatal("checkout step is required")
	}
	if checkout.With["ref"] != "${{ env.SOURCE_SHA }}" {
		t.Fatalf("checkout ref = %#v, want the validated commit", checkout.With["ref"])
	}
	if checkout.With["persist-credentials"] != false {
		t.Fatalf("checkout persist-credentials = %#v, want false", checkout.With["persist-credentials"])
	}

	usesPattern := regexp.MustCompile(`^[^@]+@[0-9a-f]{40}$`)
	for _, step := range job.Steps {
		if step.Uses != "" && !usesPattern.MatchString(step.Uses) {
			t.Fatalf("action is not pinned to a full commit SHA: %q", step.Uses)
		}
	}

	build := findPublishStep(t, job.Steps, "Build and publish image")
	if strings.Count(build.Run, "docker build") != 1 {
		t.Fatalf("image must be built exactly once: %q", build.Run)
	}
	for _, required := range []string{
		`docker build --pull --tag "$IMAGE_REF" .`,
		`docker push "$IMAGE_REF"`,
		"docker image inspect",
		"validate-image-digest.sh",
		"$GITHUB_OUTPUT",
	} {
		if !strings.Contains(build.Run, required) {
			t.Fatalf("build step does not contain %q", required)
		}
	}
	for _, forbidden := range []string{"--build-arg", "--secret", "latest"} {
		if strings.Contains(build.Run, forbidden) {
			t.Fatalf("build step contains forbidden token %q", forbidden)
		}
	}

	install := findPublishStep(t, job.Steps, "Install pinned doctl")
	if install.Env["DOCTL_VERSION"] != "2.20.0" {
		t.Fatalf("doctl version = %q", install.Env["DOCTL_VERSION"])
	}
	if len(install.Env["DOCTL_SHA256"]) != 64 || !strings.Contains(install.Run, "sha256sum --check --status") {
		t.Fatal("doctl archive must be pinned and checksum-verified")
	}

	login := findPublishStep(t, job.Steps, "Log in to DOCR")
	if !strings.Contains(login.Run, "doctl registry login --expiry-seconds 900") {
		t.Fatalf("DOCR login must use the short expiry: %q", login.Run)
	}
	if strings.Contains(login.Run, "echo") {
		t.Fatalf("DOCR login step must not echo credentials: %q", login.Run)
	}

	record := findPublishStep(t, job.Steps, "Write deployment record")
	for _, required := range []string{
		"atlas-image-digest.json",
		"GITHUB_STEP_SUMMARY",
		"$SOURCE_SHA",
		"$DOCR_REGISTRY_HOST",
		"$DOCR_REGISTRY_NAME",
		"$DOCR_REPOSITORY",
		"$IMAGE_TAG",
		"$IMMUTABLE_REF",
		"$DIGEST",
	} {
		if !strings.Contains(record.Run, required) {
			t.Fatalf("deployment record step does not contain %q", required)
		}
	}
	for _, step := range []publishStep{build, record} {
		if strings.Contains(step.Run, "DIGITALOCEAN_ACCESS_TOKEN") {
			t.Fatalf("step %q must not expose the DigitalOcean token", step.Name)
		}
	}

	upload := findPublishStep(t, job.Steps, "Upload digest artifact")
	if !strings.HasPrefix(upload.Uses, "actions/upload-artifact@") {
		t.Fatal("digest artifact upload step is required")
	}
	if upload.With["path"] != "${{ runner.temp }}/atlas-image-digest.json" {
		t.Fatalf("artifact path = %#v", upload.With["path"])
	}
	if upload.With["if-no-files-found"] != "error" {
		t.Fatalf("artifact must fail when the digest file is missing: %#v", upload.With["if-no-files-found"])
	}

	logout := findPublishStep(t, job.Steps, "Log out of DOCR")
	if logout.If != "always()" {
		t.Fatalf("DOCR logout must run always, got %q", logout.If)
	}
}

func TestValidateImageDigestScript(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	reference := "registry.digitalocean.com/atlas-staging/atlas@" + digest
	tests := []struct {
		name    string
		args    []string
		wantErr bool
	}{
		{name: "valid digest", args: []string{digest}},
		{name: "valid immutable reference", args: []string{digest, reference}},
		{name: "missing digest", wantErr: true},
		{name: "malformed digest", args: []string{"sha256:abc"}, wantErr: true},
		{name: "uppercase digest", args: []string{"sha256:" + strings.Repeat("A", 64)}, wantErr: true},
		{name: "tag reference", args: []string{digest, "registry.digitalocean.com/atlas-staging/atlas:latest"}, wantErr: true},
		{name: "mismatched reference digest", args: []string{digest, "registry.digitalocean.com/atlas-staging/atlas@sha256:" + strings.Repeat("b", 64)}, wantErr: true},
		{name: "invalid registry host", args: []string{digest, "example.com/atlas-staging/atlas@" + digest}, wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			args := append([]string{"validate-image-digest.sh"}, test.args...)
			command := exec.Command("sh", args...)
			var stderr bytes.Buffer
			command.Stderr = &stderr
			err := command.Run()
			if (err != nil) != test.wantErr {
				t.Fatalf("error = %v, wantErr %v, stderr = %q", err, test.wantErr, stderr.String())
			}
		})
	}
}

func requireStringList(t *testing.T, value any, want []string) {
	t.Helper()
	values, ok := value.([]any)
	if !ok {
		t.Fatalf("value is not a list: %#v", value)
	}
	if len(values) != len(want) {
		t.Fatalf("list = %#v, want %#v", values, want)
	}
	for i, item := range values {
		if item != want[i] {
			t.Fatalf("list = %#v, want %#v", values, want)
		}
	}
}

func findPublishStep(t *testing.T, steps []publishStep, name string) publishStep {
	t.Helper()
	if name == "" {
		for _, step := range steps {
			if strings.HasPrefix(step.Uses, "actions/checkout@") {
				return step
			}
		}
		t.Fatal("checkout step not found")
	}
	for _, step := range steps {
		if step.Name == name {
			return step
		}
	}
	t.Fatalf("step %q not found", name)
	return publishStep{}
}
