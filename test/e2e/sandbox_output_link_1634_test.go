//go:build e2e

package e2e_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"vornik.io/vornik/internal/sandboxtool"
)

// GitHub #1634 (security): a program in the sandbox leaves a link to a host
// file as its result. A real container, so the mounts and the user are real.
func TestSandboxOutput1634_ALinkIsRefused(t *testing.T) {
	image := buildAgentImage(t)
	r, err := sandboxtool.New(sandboxtool.Config{Image: image, ScratchRoot: t.TempDir()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("host secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	spec := sandboxtool.Spec{Feature: sandboxtool.FeatureRender, Entrypoint: "ln",
		Args: []string{"-s", secret, "/out/output.html"}, Inputs: []sandboxtool.Input{{Name: "a", Data: []byte("a")}}}
	res, err := r.Run(context.Background(), spec)
	if err == nil {
		b, _ := os.ReadFile(filepath.Join(res.OutDir, "output.html"))
		res.Close()
		t.Fatalf("the result was handed to the caller; it reads %q", b)
	}
	t.Log(err)

	spec.Entrypoint, spec.Args = "cp", []string{"/in/a", "/out/output.html"}
	res, err = r.Run(context.Background(), spec)
	if err != nil {
		t.Fatalf("an ordinary file is refused: %v", err)
	}
	res.Close()
}
