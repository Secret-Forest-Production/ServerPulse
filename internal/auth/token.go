// Package auth implements bearer-token authentication with scopes, the
// Tailscale peer check, and failed-auth rate limiting for the agent.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"math/big"
	"strings"
)

// TokenPrefix marks ServerPulse tokens so they are recognisable in configs
// and secret scanners.
const TokenPrefix = "spk_"

const base62 = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// NewToken returns a random token: "spk_" + 32 random bytes in base62.
func NewToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	n := new(big.Int).SetBytes(b)
	base := big.NewInt(int64(len(base62)))
	mod := new(big.Int)
	var sb strings.Builder
	for n.Sign() > 0 {
		n.DivMod(n, base, mod)
		sb.WriteByte(base62[mod.Int64()])
	}
	return TokenPrefix + sb.String(), nil
}

// Hash returns the lowercase hex SHA-256 stored in agent configs.
func Hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Scope orders permissions: a higher scope includes the lower ones.
type Scope int

const (
	ScopeNone Scope = iota
	ScopeRead
	ScopeAdmin
)

func ParseScope(s string) (Scope, error) {
	switch s {
	case "read":
		return ScopeRead, nil
	case "admin":
		return ScopeAdmin, nil
	default:
		return ScopeNone, fmt.Errorf("unknown scope %q", s)
	}
}

func (s Scope) String() string {
	switch s {
	case ScopeRead:
		return "read"
	case ScopeAdmin:
		return "admin"
	default:
		return "none"
	}
}

// Identity is the authenticated caller.
type Identity struct {
	Name  string
	Scope Scope
	// Cluster is set for the master's cluster token. It may watch and proxy
	// node-scoped calls, which the per-method rules treat as admin.
	Cluster bool
}

type entry struct {
	hash     [sha256.Size]byte
	identity Identity
}

// Verifier checks presented tokens against configured hashes.
type Verifier struct {
	entries []entry
}

// TokenConfig is one configured token, mirroring config.Token.
type TokenConfig struct {
	Name   string
	SHA256 string
	Scope  string
}

func NewVerifier(tokens []TokenConfig, clusterSHA256 string) (*Verifier, error) {
	v := &Verifier{}
	for _, t := range tokens {
		scope, err := ParseScope(t.Scope)
		if err != nil {
			return nil, fmt.Errorf("token %q: %w", t.Name, err)
		}
		if err := v.add(t.SHA256, Identity{Name: t.Name, Scope: scope}); err != nil {
			return nil, fmt.Errorf("token %q: %w", t.Name, err)
		}
	}
	if clusterSHA256 != "" {
		if err := v.add(clusterSHA256, Identity{Name: "cluster", Scope: ScopeAdmin, Cluster: true}); err != nil {
			return nil, fmt.Errorf("cluster token: %w", err)
		}
	}
	return v, nil
}

func (v *Verifier) add(hexHash string, id Identity) error {
	raw, err := hex.DecodeString(hexHash)
	if err != nil || len(raw) != sha256.Size {
		return fmt.Errorf("invalid sha256 %q", hexHash)
	}
	e := entry{identity: id}
	copy(e.hash[:], raw)
	v.entries = append(v.entries, e)
	return nil
}

// Verify compares against every entry in constant time per entry and does
// not stop early, so timing does not reveal which entry matched.
func (v *Verifier) Verify(token string) (Identity, bool) {
	sum := sha256.Sum256([]byte(token))
	var found Identity
	ok := 0
	for _, e := range v.entries {
		if subtle.ConstantTimeCompare(sum[:], e.hash[:]) == 1 {
			found = e.identity
			ok = 1
		}
	}
	return found, ok == 1
}
