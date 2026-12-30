// Package seal encrypts what giteond keeps in its database.
package seal

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"fmt"
)

// Key derives a key for one purpose, so that what is made for one is worth nothing for another.
func Key(key []byte, purpose string) ([]byte, error) {
	if len(key) < 32 {
		return nil, fmt.Errorf("the key has %d bytes, and needs 32", len(key))
	}
	return hkdf.Key(sha256.New, key, nil, purpose, 32)
}

// New returns a cipher for one purpose. Bind each value to its row with the additional data, and pass no nonce.
func New(key []byte, purpose string) (cipher.AEAD, error) {
	derived, err := Key(key, purpose)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(derived)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}
