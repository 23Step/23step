package tenant

import (
	"errors"
	"testing"
)

func TestIsConnSlotExhausted(t *testing.T) {
	if isConnSlotExhausted(nil) {
		t.Fatal("nil error reported as exhausted")
	}
	if isConnSlotExhausted(errors.New("password authentication failed")) {
		t.Fatal("auth error reported as exhausted")
	}
	if !isConnSlotExhausted(errors.New("FATAL: remaining connection slots are reserved for roles with the SUPERUSER attribute (SQLSTATE 53300)")) {
		t.Fatal("SQLSTATE 53300 not detected")
	}
	if !isConnSlotExhausted(errors.New("pq: remaining connection slots are reserved")) {
		t.Fatal("remaining connection slots message not detected")
	}
}
