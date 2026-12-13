package storage

import (
	"encoding/json"
	"nextshell.dev/v2/internal/model"
)

// Preferences overlays newly added defaults and never reads v1 databases/keychains.
func (s *Store) Preferences() (model.Preferences, error) {
	p := model.DefaultPreferences()
	raw, ok, err := s.setting("preferences_v2")
	if !ok {
		return p, err
	}
	if err = json.Unmarshal([]byte(raw), &p); err != nil {
		return p, err
	}
	return p, p.Validate()
}
func (s *Store) SavePreferences(p model.Preferences) error {
	if err := p.Validate(); err != nil {
		return err
	}
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return s.setSetting("preferences_v2", string(b))
}
