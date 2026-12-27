package vue

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"strings"
)

const (
	passwordHashIterations = 100_000
	passwordHashSaltLen    = 16
	passwordHashKeyLen     = 32
)

// hashPassword returns a salted hash of password, as "<salt>$<key>" in base64.
func hashPassword(password string) (string, error) {
	salt := make([]byte, passwordHashSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, passwordHashIterations, passwordHashKeyLen)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(salt) + "$" + base64.StdEncoding.EncodeToString(key), nil
}

// passwordMatches reports whether hash is a hashPassword result for password.
func passwordMatches(hash, password string) bool {
	saltPart, keyPart, ok := strings.Cut(hash, "$")
	if !ok {
		return false
	}
	salt, err := base64.StdEncoding.DecodeString(saltPart)
	if err != nil {
		return false
	}
	want, err := base64.StdEncoding.DecodeString(keyPart)
	if err != nil || len(want) != passwordHashKeyLen {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, passwordHashIterations, passwordHashKeyLen)
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}
