package x11

import (
	"testing"

	"github.com/23Step/23step-client/cli/internal/contract"
)

func TestCategory(t *testing.T) {
	cases := []struct {
		sym  uint32
		want string
	}{
		{'a', contract.KeyLetter},
		{'Z', contract.KeyLetter},
		{'3', contract.KeyDigit},
		{xkKP0, contract.KeyDigit},
		{xkReturn, contract.KeyEnter},
		{xkKPEnter, contract.KeyEnter},
		{xkShiftL, contract.KeyModifier},
		{xkHyperR, contract.KeyModifier},
		{xkNumLock, contract.KeyModifier},
		{xkSpace, contract.KeySpace},
		{xkTab, contract.KeyTab},
		{xkEscape, contract.KeyEscape},
		{xkBackspace, contract.KeyBackspace},
		{xkF1 + 4, contract.KeyFunction},
		{xkLeft, contract.KeyNavigation},
		{xkDelete, contract.KeyNavigation},
		{'.', contract.KeyPunctuation},
		{0, contract.KeyOther},
		{0x1008ff11, contract.KeyOther},
	}
	for _, tc := range cases {
		if got := Category(tc.sym); got != tc.want {
			t.Errorf("keysym %#x: got %s want %s", tc.sym, got, tc.want)
		}
	}
}
