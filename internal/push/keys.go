package push

import (
	"crypto/ecdh"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	webpush "github.com/SherClockHolmes/webpush-go"
)

type vapidKeys struct {
	Private string `json:"private"`
	Public  string `json:"public"`
}

func loadVAPIDKeys(stateDir string) (vapidKeys, error) {
	var keys vapidKeys
	if stateDir == "" {
		return keys, errors.New("push private state directory is required")
	}
	dir := filepath.Join(stateDir, "notifications", "push")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return keys, fmt.Errorf("create push private directory: %w", err)
	}
	for _, p := range []string{filepath.Join(stateDir, "notifications"), dir} {
		info, err := os.Lstat(p)
		if err != nil {
			return keys, err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return keys, errors.New("push private state must use real directories")
		}
		if err := os.Chmod(p, 0o700); err != nil {
			return keys, err
		}
	}
	path := filepath.Join(dir, "vapid.json")
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		keys.Private, keys.Public, err = webpush.GenerateVAPIDKeys()
		if err != nil {
			return keys, errors.New("generate push keys")
		}
		data, err := json.Marshal(keys)
		if err != nil {
			return keys, err
		}
		file, err := os.CreateTemp(dir, ".vapid-*")
		if err != nil {
			return keys, err
		}
		temp := file.Name()
		defer os.Remove(temp)
		if err = file.Chmod(0o600); err == nil {
			_, err = file.Write(data)
		}
		if err == nil {
			err = file.Sync()
		}
		closeErr := file.Close()
		if err == nil {
			err = closeErr
		}
		if err != nil {
			return keys, err
		}
		// Link publishes a complete file without replacing a key created by another
		// startup. A crash before publication leaves only an unused temporary file.
		if err = os.Link(temp, path); err != nil && !errors.Is(err, os.ErrExist) {
			return keys, err
		}
		if directory, err := os.Open(dir); err == nil {
			_ = directory.Sync()
			_ = directory.Close()
		}
	} else if err != nil {
		return keys, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return keys, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > 4096 {
		return keys, errors.New("invalid push key file")
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return keys, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return keys, err
	}
	if err := json.Unmarshal(data, &keys); err != nil {
		return keys, errors.New("invalid push key file")
	}
	private, err := base64.RawURLEncoding.DecodeString(keys.Private)
	if err != nil {
		return keys, errors.New("invalid push private key")
	}
	key, err := ecdh.P256().NewPrivateKey(private)
	if err != nil {
		return keys, errors.New("invalid push private key")
	}
	if base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()) != keys.Public {
		return keys, errors.New("push key pair does not match")
	}
	return keys, nil
}

func (k vapidKeys) generation() string {
	if k.Public == "" {
		return ""
	}
	digest := sha256.Sum256([]byte(k.Public))
	return base64.RawURLEncoding.EncodeToString(digest[:16])
}
