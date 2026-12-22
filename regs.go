package main

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"time"
)

// Registrations are kept on disk so that phones and FreePBX can ring straight
// after a restart, instead of when they next check in minutes later.

type savedReg struct {
	Contact, Addr, Agent string
	Expires              time.Time
}

func (e *engine) saveRegs() {
	out := map[string]savedReg{}
	for u, r := range e.regs {
		out[u] = savedReg{r.contact, r.addr.String(), r.agent, r.expires}
	}
	b, _ := json.Marshal(out)
	os.WriteFile(filepath.Join(e.cfg.dir, "phones.json"), b, 0o600)
}

func (e *engine) loadRegs() {
	b, err := os.ReadFile(filepath.Join(e.cfg.dir, "phones.json"))
	if err != nil {
		return
	}
	var in map[string]savedReg
	if json.Unmarshal(b, &in) != nil {
		return
	}
	for u, r := range in {
		a, err := net.ResolveUDPAddr("udp4", r.Addr)
		if err == nil && e.phone(u) != nil && time.Now().Before(r.Expires) {
			e.regs[u] = &registration{contact: r.Contact, addr: a, agent: r.Agent, expires: r.Expires}
		}
	}
}
