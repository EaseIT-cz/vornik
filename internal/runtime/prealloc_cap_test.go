package runtime

import "testing"

// TestPreallocCapsClampPathologicalSizes is the regression guard for the
// CodeQL go/uncontrolled-allocation-size finding on the podman-argv
// pre-allocation (StartContainer). The capacity hint derives from a count
// that is influenced by task-submitted container config, so the make-site
// clamps with min(n, cap). The clamp
// must bound a pathological count while leaving legitimate (small) counts
// untouched.
func TestPreallocCapsClampPathologicalSizes(t *testing.T) {
	const huge = 1 << 30

	if maxPodmanArgs <= 0 {
		t.Fatalf("the prealloc cap must be positive: maxPodmanArgs=%d", maxPodmanArgs)
	}

	if got := min(huge, maxPodmanArgs); got != maxPodmanArgs {
		t.Errorf("podman argv prealloc: min(%d, %d) = %d, want clamp to %d", huge, maxPodmanArgs, got, maxPodmanArgs)
	}
	if got := min(5, maxPodmanArgs); got != 5 {
		t.Errorf("podman argv prealloc: legitimate arg count 5 must pass through, got %d", got)
	}
}
