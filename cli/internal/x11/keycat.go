package x11

import "github.com/23Step/23step-client/cli/internal/contract"

// X11 keysyms. Only the category is ever returned to callers.
const (
	xkSpace      = 0x0020
	xkBackspace  = 0xff08
	xkTab        = 0xff09
	xkReturn     = 0xff0d
	xkEscape     = 0xff1b
	xkHome       = 0xff50
	xkLeft       = 0xff51
	xkUp         = 0xff52
	xkRight      = 0xff53
	xkDown       = 0xff54
	xkPageUp     = 0xff55
	xkPageDown   = 0xff56
	xkEnd        = 0xff57
	xkInsert     = 0xff63
	xkNumLock    = 0xff7f
	xkScrollLock = 0xff14
	xkModeSwitch = 0xff7e
	xkKPEnter    = 0xff8d
	xkKP0        = 0xffb0
	xkKP9        = 0xffb9
	xkF1         = 0xffbe
	xkF35        = 0xffe0
	xkShiftL     = 0xffe1
	xkHyperR     = 0xffee
	xkISOLevel3  = 0xfe03
	xkDelete     = 0xffff
)

// Category maps a level-0 keysym to a coarse class. The keysym itself is not
// logged and is not placed in frame metadata.
func Category(keysym uint32) string {
	switch {
	case keysym == 0:
		return contract.KeyOther
	case keysym == xkReturn || keysym == xkKPEnter:
		return contract.KeyEnter
	case keysym == xkSpace:
		return contract.KeySpace
	case keysym == xkTab:
		return contract.KeyTab
	case keysym == xkEscape:
		return contract.KeyEscape
	case keysym == xkBackspace:
		return contract.KeyBackspace
	case keysym >= xkShiftL && keysym <= xkHyperR:
		return contract.KeyModifier
	case keysym == xkNumLock || keysym == xkScrollLock || keysym == xkModeSwitch || keysym == xkISOLevel3:
		return contract.KeyModifier
	case keysym >= xkF1 && keysym <= xkF35:
		return contract.KeyFunction
	case (keysym >= xkHome && keysym <= xkEnd) || keysym == xkInsert || keysym == xkDelete:
		return contract.KeyNavigation
	case keysym >= xkKP0 && keysym <= xkKP9:
		return contract.KeyDigit
	case keysym >= '0' && keysym <= '9':
		return contract.KeyDigit
	case (keysym >= 'a' && keysym <= 'z') || (keysym >= 'A' && keysym <= 'Z'):
		return contract.KeyLetter
	case keysym >= 0x21 && keysym <= 0x7e:
		return contract.KeyPunctuation
	default:
		return contract.KeyOther
	}
}
