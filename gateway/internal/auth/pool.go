package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/chasedputnam/go-kiro-gateway/gateway/internal/config"
)

// AccountPool keeps credentials independent. Selection changes only after an
// explicit quota rejection; each outbound attempt holds its selected manager.
type AccountPool struct {
	mu       sync.Mutex
	accounts []AuthManager
	blocked  []time.Time
	current  int
}

type accountConfig struct {
	Accounts []struct {
		Name       string `json:"name"`
		DB         string `json:"db"`
		ProfileARN string `json:"profile_arn"`
	} `json:"accounts"`
}

func NewAccountPool(cfg *config.Config) (*AccountPool, error) {
	b, err := os.ReadFile(cfg.AccountsFile)
	if err != nil {
		return nil, err
	}
	var file accountConfig
	if err := json.Unmarshal(b, &file); err != nil {
		return nil, err
	}
	if len(file.Accounts) == 0 {
		return nil, fmt.Errorf("accounts file contains no accounts")
	}
	p := &AccountPool{}
	seen := map[string]bool{}
	for _, a := range file.Accounts {
		if a.Name == "" || a.DB == "" || a.ProfileARN == "" || seen[a.Name] {
			return nil, fmt.Errorf("each account requires a unique name, db and profile_arn")
		}
		seen[a.Name] = true
		path := a.DB
		if !filepath.IsAbs(path) {
			path = filepath.Join(filepath.Dir(cfg.AccountsFile), path)
		}
		c := *cfg
		c.CLIDBFile = path
		c.CredsFile = ""
		c.RefreshToken = ""
		c.ProfileARN = a.ProfileARN
		m, err := NewAuthManager(&c)
		if err != nil {
			return nil, fmt.Errorf("account %s: %w", a.Name, err)
		}
		if m.ProfileARN() != a.ProfileARN {
			return nil, fmt.Errorf("account %s profile does not match database", a.Name)
		}
		p.accounts = append(p.accounts, m)
	}
	p.blocked = make([]time.Time, len(p.accounts))
	return p, nil
}

// Select returns one consistent account for a complete upstream attempt.
func (p *AccountPool) Select() (AuthManager, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := 0; i < len(p.accounts); i++ {
		n := (p.current + i) % len(p.accounts)
		if !time.Now().Before(p.blocked[n]) {
			p.current = n
			return p.accounts[n], n
		}
	}
	return p.accounts[p.current], p.current
}

// Reject marks a quota-exhausted account temporarily unavailable. It returns
// false when every account is exhausted, preserving the upstream error.
func (p *AccountPool) Reject(index int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.blocked[index] = time.Now().Add(time.Hour)
	for i := 1; i <= len(p.accounts); i++ {
		n := (index + i) % len(p.accounts)
		if !time.Now().Before(p.blocked[n]) {
			p.current = n
			return true
		}
	}
	return false
}
func (p *AccountPool) GetAccessToken(c context.Context) (string, error) {
	m, _ := p.Select()
	return m.GetAccessToken(c)
}
func (p *AccountPool) ForceRefresh(c context.Context) error {
	m, _ := p.Select()
	return m.ForceRefresh(c)
}
func (p *AccountPool) AuthType() AuthType  { m, _ := p.Select(); return m.AuthType() }
func (p *AccountPool) ProfileARN() string  { m, _ := p.Select(); return m.ProfileARN() }
func (p *AccountPool) Fingerprint() string { m, _ := p.Select(); return m.Fingerprint() }
func (p *AccountPool) APIHost() string     { m, _ := p.Select(); return m.APIHost() }
func (p *AccountPool) QHost() string       { m, _ := p.Select(); return m.QHost() }
