// Package transportidentity owns the persistent iroh endpoint identity.
package transportidentity

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

var encoding = base32.NewEncoding("ybndrfg8ejkmcpqxot1uwisza345h769").WithPadding(base32.NoPadding)

// Load returns the persistent seed and endpoint ID, creating them only when
// neither key file exists. A malformed private key is never replaced.
func Load(dir string) ([]byte, string, error) {
	if runtime.GOOS == "windows" {
		return nil, "", errors.New("Windows private key ACL verification is not implemented")
	}
	privatePath := filepath.Join(dir, "pigeons_ed25519")
	publicPath := privatePath + ".pub"
	seed, err := readKey(privatePath, true)
	if errors.Is(err, os.ErrNotExist) {
		if _, err := os.Lstat(publicPath); err == nil {
			seed, err = readKey(privatePath, true)
			if errors.Is(err, os.ErrNotExist) {
				return nil, "", errors.New("public key exists without private key")
			}
			if err != nil {
				return nil, "", fmt.Errorf("read private key: %w", err)
			}
			return finish(publicPath, seed)
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, "", fmt.Errorf("inspect public key: %w", err)
		}
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, "", fmt.Errorf("create identity directory: %w", err)
		}
		seed = make([]byte, ed25519.SeedSize)
		if _, err := rand.Read(seed); err != nil {
			return nil, "", fmt.Errorf("generate identity: %w", err)
		}
		writeErr := writeKey(privatePath, seed, false)
		if errors.Is(writeErr, os.ErrExist) {
			seed, err = readKey(privatePath, true)
		} else if writeErr != nil {
			return nil, "", fmt.Errorf("create private key: %w", writeErr)
		} else {
			err = nil
		}
	}
	if err != nil {
		return nil, "", fmt.Errorf("read private key: %w", err)
	}
	return finish(publicPath, seed)
}

func finish(publicPath string, seed []byte) ([]byte, string, error) {
	public := ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)
	stored, err := readKey(publicPath, false)
	if err != nil || !bytes.Equal(stored, public) {
		if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, errInvalidKey) {
			return nil, "", fmt.Errorf("read public key: %w", err)
		}
		if err := writeKey(publicPath, public, true); err != nil {
			// A competing repair may already have installed the same public key.
			stored, readErr := readKey(publicPath, false)
			if readErr != nil || !bytes.Equal(stored, public) {
				return nil, "", fmt.Errorf("repair public key: %w", err)
			}
		}
	}
	return seed, hex.EncodeToString(public), nil
}

var errInvalidKey = errors.New("invalid key")

func readKey(path string, private bool) ([]byte, error) {
	f, err := openKey(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if private {
		if err := checkPrivateFile(f); err != nil {
			return nil, err
		}
	}
	data, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return nil, err
	}
	text := strings.TrimSpace(string(data))
	key, err := encoding.DecodeString(text)
	if err != nil || len(key) != ed25519.SeedSize || encoding.EncodeToString(key) != text {
		return nil, errInvalidKey
	}
	return key, nil
}

func writeKey(path string, key []byte, replace bool) error {
	f, err := createKeyTemp(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.WriteString(encoding.EncodeToString(key)); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if replace {
		return os.Rename(f.Name(), path)
	}
	return os.Link(f.Name(), path)
}
