package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
)

// obscureKey is rclone's fixed key (fs/config/obscure). Passwords in
// rclone.conf are AES-CTR encrypted with it and base64url encoded; this is
// obfuscation, not protection, which is why the file lives in the plugin's
// 0700 secrets directory.
var obscureKey = []byte{
	0x9c, 0x93, 0x5b, 0x48, 0x73, 0x0a, 0x55, 0x4d,
	0x6b, 0xfd, 0x7c, 0x63, 0xc8, 0x86, 0xa9, 0x2b,
	0xd3, 0x90, 0x19, 0x8e, 0xb8, 0x12, 0x8a, 0xfb,
	0xf4, 0xde, 0x16, 0x2b, 0x8b, 0x95, 0xf6, 0x38,
}

// obscure encodes a password the way `rclone obscure` does.
func obscure(plain string) (string, error) {
	block, err := aes.NewCipher(obscureKey)
	if err != nil {
		return "", err
	}
	out := make([]byte, aes.BlockSize+len(plain))
	iv := out[:aes.BlockSize]
	if _, err := io.ReadFull(rand.Reader, iv); err != nil {
		return "", err
	}
	cipher.NewCTR(block, iv).XORKeyStream(out[aes.BlockSize:], []byte(plain))
	return base64.RawURLEncoding.EncodeToString(out), nil
}

// reveal decodes an obscured password (`rclone reveal`).
func reveal(obscured string) (string, error) {
	data, err := base64.RawURLEncoding.DecodeString(obscured)
	if err != nil {
		return "", errors.New("not an obscured password")
	}
	if len(data) < aes.BlockSize {
		return "", errors.New("obscured password too short")
	}
	block, err := aes.NewCipher(obscureKey)
	if err != nil {
		return "", err
	}
	plain := make([]byte, len(data)-aes.BlockSize)
	cipher.NewCTR(block, data[:aes.BlockSize]).XORKeyStream(plain, data[aes.BlockSize:])
	return string(plain), nil
}
