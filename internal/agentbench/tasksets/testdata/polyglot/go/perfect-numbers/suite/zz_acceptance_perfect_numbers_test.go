package perfectnumbers

import "testing"

func TestAcceptance_ZeroGivesPositiveRequiredError(t *testing.T) {
	// GivesPositiveRequiredError
	if _, err := Classify(0); err != ErrOnlyPositive {
		t.Fatalf("Classify(0) expected error %v, got: %v", ErrOnlyPositive, err)
	}
}

func TestAcceptance_ClassifiesCorrectly(t *testing.T) {
	for _, tc := range classificationTestCases {
		t.Run(tc.description, func(t *testing.T) {
			actual, err := Classify(tc.input)
			switch {
			case !tc.ok:
				// expect error
				if err == nil {
					t.Fatalf("Classify(%d) expected error, got: %v", tc.input, actual)
				}
			case err != nil:
				t.Fatalf("Classify(%d) returned error: %v, want: %v", tc.input, err, tc.expected)
			case actual != tc.expected:
				t.Fatalf("Classify(%d) = %v, want: %v", tc.input, actual, tc.expected)
			}
		})
	}
}

// Test that the classifications are not equal to each other.
// If they are equal, then the tests will return false positives.
func TestAcceptance_ClassificationsNotEqual(t *testing.T) {
	classifications := []struct {
		class Classification
		name  string
	}{
		{ClassificationAbundant, "ClassificationAbundant"},
		{ClassificationDeficient, "ClassificationDeficient"},
		{ClassificationPerfect, "ClassificationPerfect"},
	}

	for i, pair1 := range classifications {
		for j := i + 1; j < len(classifications); j++ {
			pair2 := classifications[j]
			if pair1.class == pair2.class {
				t.Fatalf("%s should not be equal to %s", pair1.name, pair2.name)
			}
		}
	}
}

func BenchmarkClassify(b *testing.B) {
	for b.Loop() {
		for _, c := range classificationTestCases {
			Classify(c.input)
		}
	}
}
