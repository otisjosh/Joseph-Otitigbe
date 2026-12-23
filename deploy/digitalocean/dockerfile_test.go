package digitalocean

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

const expectedRuntimeImage = "gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5"

func TestDockerfileRuntimeImageIsPinnedDistrolessNonroot(t *testing.T) {
	raw, err := os.ReadFile("../../Dockerfile")
	if err != nil {
		t.Fatalf("read Dockerfile: %v", err)
	}

	var images []string
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || !strings.EqualFold(fields[0], "FROM") {
			continue
		}
		imageIndex := 1
		for imageIndex < len(fields) && strings.HasPrefix(fields[imageIndex], "--") {
			imageIndex++
		}
		if imageIndex < len(fields) {
			images = append(images, fields[imageIndex])
		}
	}
	if len(images) == 0 {
		t.Fatal("Dockerfile has no FROM instruction")
	}

	runtimeImage := images[len(images)-1]
	if runtimeImage != expectedRuntimeImage {
		t.Fatalf("runtime image = %q, want %q", runtimeImage, expectedRuntimeImage)
	}
	if !regexp.MustCompile(`^gcr\.io/distroless/static-debian13:nonroot@sha256:[0-9a-f]{64}$`).MatchString(runtimeImage) {
		t.Fatalf("runtime image is not the pinned static-debian13 nonroot variant: %q", runtimeImage)
	}
	for _, image := range images[:len(images)-1] {
		if strings.Contains(image, "distroless") {
			t.Fatalf("unexpected non-final Distroless stage: %q", image)
		}
	}
}
