package proteintranslation

import "errors"

var ErrStop = errors.New("stop")

var ErrInvalidBase = errors.New("invalid base")

func FromRNA(rna string) ([]string, error) {
	panic("Please implement the FromRNA function")
}

func FromCodon(codon string) (string, error) {
	panic("Please implement the FromCodon function")
}
