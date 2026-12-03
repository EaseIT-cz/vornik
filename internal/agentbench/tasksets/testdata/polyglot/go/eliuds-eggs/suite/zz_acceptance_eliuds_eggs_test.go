package eliudseggs

import "testing"

func TestAcceptance_EggCount(t *testing.T) {
	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			got := EggCount(tc.input)
			if got != tc.expected {
				t.Fatalf("EggCount(%d) = %d, want: %d", tc.input, got, tc.expected)
			}
		})
	}
}

func BenchmarkEggCount(b *testing.B) {
	for b.Loop() {
		for _, tc := range testCases {
			EggCount(tc.input)
		}
	}
}
