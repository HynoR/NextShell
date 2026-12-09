//go:build !darwin

package keychain

func available() bool                                    { return false }
func load(service, account string) ([]byte, bool, error) { return nil, false, ErrUnavailable }
func save(service, account string, key []byte) error     { return ErrUnavailable }
func remove(service, account string) error               { return ErrUnavailable }
