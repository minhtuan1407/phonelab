package httpapi

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
)

type Credential struct {
	Algorithm  string `json:"algorithm"`
	Iterations int    `json:"iterations"`
	Salt       []byte `json:"salt"`
	Hash       []byte `json:"hash"`
}

func HashPassword(password string) (Credential, error) {
	if len(password) < 12 || len(password) > 128 {
		return Credential{}, errors.New("password_length_must_be_12_to_128_bytes")
	}
	salt := make([]byte, 32)
	if _, err := rand.Read(salt); err != nil {
		return Credential{}, err
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, 210000, 32)
	if err != nil {
		return Credential{}, err
	}
	return Credential{Algorithm: "pbkdf2-sha256", Iterations: 210000, Salt: salt, Hash: key}, nil
}

func (c Credential) Valid() bool {
	return c.Algorithm == "pbkdf2-sha256" && c.Iterations >= 100000 && c.Iterations <= 1000000 && len(c.Salt) == 32 && len(c.Hash) == 32
}
func (c Credential) Verify(password string) bool {
	if !c.Valid() || len(password) > 128 {
		return false
	}
	key, err := pbkdf2.Key(sha256.New, password, c.Salt, c.Iterations, 32)
	return err == nil && subtle.ConstantTimeCompare(key, c.Hash) == 1
}

func token() (string, error) {
	data := make([]byte, 32)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}
