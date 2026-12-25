package webconfig

import (
	"context"
	"crypto/subtle"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"golang.org/x/crypto/bcrypt"
)

// hashing limits the passwords checked at the same time, as this is slow on purpose.
var hashing = make(chan struct{}, 1)

// Passwords are those of some users. They do not change, except the known ones.
type Passwords struct {
	// hashes has the hash of the password of each user.
	hashes map[string]string
	// known has the last valid password of each user, not to compute its hash each time.
	known sync.Map
}

// NewPasswords gets the bcrypt hash of the password of each user.
func NewPasswords(hashes map[string]string) *Passwords { return &Passwords{hashes: hashes} }

// CheckUser finds what is wrong with a user. The error does not have the hash.
func CheckUser(name, hash string) error {
	if name == "" || strings.Contains(name, ":") {
		return fmt.Errorf("invalid user name %q: it must not be empty nor contain a colon", name)
	}
	if _, err := bcrypt.Cost([]byte(hash)); err != nil {
		return fmt.Errorf("the password of the user %q must be a bcrypt hash", name)
	}
	return nil
}

// Valid tells whether this is the password of the user.
func (p *Passwords) Valid(ctx context.Context, user, password string) bool {
	if len(p.hashes) == 0 {
		return false
	}
	hash, exists := p.hashes[user]
	if !exists {
		// It takes the same time as for a user that exists, not to tell which ones do.
		hash = p.hashes[slices.Min(slices.Collect(maps.Keys(p.hashes)))]
	} else if known, ok := p.known.Load(user); ok && subtle.ConstantTimeCompare([]byte(known.(string)), []byte(password)) == 1 {
		return true
	}
	select {
	case hashing <- struct{}{}:
		defer func() { <-hashing }()
	case <-ctx.Done():
		return false
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil || !exists {
		return false
	}
	p.known.Store(user, password)
	return true
}
