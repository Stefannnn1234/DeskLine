package main

import (
	"crypto/rand"
	"encoding/json"
	"math/big"
	"os"
	"path/filepath"
)

// pbxUser is the login a FreePBX or Asterisk trunk registers with. To DeskLine
// it is just another phone, one that happens to have extensions behind it.
// It also arrives as the called number, so it's what FreePBX's inbound route
// has to match. Digits only, because that field expects a phone number.
const pbxUser = "8000"

type phoneCfg struct {
	User     string `json:"user"`
	Password string `json:"password"`
	Name     string `json:"name"`
}

type config struct {
	Phones    []phoneCfg `json:"phones"`
	KeepAwake bool       `json:"keepAwake"`
	MuteTab   bool       `json:"muteTab"`
	SIPPort   int        `json:"sipPort"`
	WebSalt   string     `json:"webSalt,omitempty"` // server version only
	WebHash   string     `json:"webHash,omitempty"`
	PCs       []pcCfg    `json:"pcs,omitempty"`   // paired companions
	RanAs     string     `json:"ranAs,omitempty"` // version that last started the browser
	GVSeen    bool       `json:"gvSeen"`          // the extension has connected at least once
	dir       string
}

func randomPassword() string {
	const cs = "abcdefghjkmnpqrstuvwxyz23456789" // nothing easy to misread
	b := make([]byte, 12)
	for i := range b {
		n, _ := rand.Int(rand.Reader, big.NewInt(int64(len(cs))))
		b[i] = cs[n.Int64()]
	}
	return string(b)
}

func loadConfig(dir string) (*config, error) {
	c := &config{KeepAwake: true, MuteTab: true, SIPPort: defaultSIPPort, dir: dir}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err == nil {
		if err = json.Unmarshal(b, c); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if len(c.Phones) == 0 {
		c.Phones = []phoneCfg{{pbxUser, randomPassword(), "FreePBX"}}
		if osName == "windows" { // a server normally has FreePBX in front
			c.Phones = append(c.Phones, phoneCfg{"101", randomPassword(), "Phone 1"}, phoneCfg{"102", randomPassword(), "Phone 2"})
		}
		return c, c.save()
	}
	return c, nil
}

func (c *config) save() error {
	b, _ := json.MarshalIndent(c, "", "  ")
	tmp := filepath.Join(c.dir, "config.json.tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(c.dir, "config.json"))
}
