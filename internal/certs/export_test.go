package certs

import (
	"crypto"
	"time"
)

// CA is the ACME client as the manager uses it, for a fake in the tests.
type CA = ca

// SetCA replaces the ACME client. It is called before Run.
func (m *Manager) SetCA(f func(directory string, key crypto.Signer, account string) CA) {
	m.newCA = f
}

// SetAfter replaces the timer between checks. It is called before Run.
func (m *Manager) SetAfter(f func(time.Duration) <-chan time.Time) {
	m.after = f
}
