package sumofmultiples

import "testing"

func TestAcceptance_SumMultiples(t *testing.T) {
	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			actual := SumMultiples(tc.limit, tc.divisors...)
			if actual != tc.expected {
				t.Fatalf("SumMultiples(%d, %#v) = %d, want: %d", tc.limit, tc.divisors, actual, tc.expected)
			}
		})
	}
}

func BenchmarkSumMultiples(b *testing.B) {
	for b.Loop() {
		for _, tc := range testCases {
			SumMultiples(tc.limit, tc.divisors...)
		}
	}
}
