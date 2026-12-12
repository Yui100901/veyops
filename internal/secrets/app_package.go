package secrets

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
)

const PackageHeaderSize = 80

// RewrapPackageHeader changes the wrapping key of a VEYAPP01 archive. The
// payload's encrypted bytes, authentication tag and nonce remain portable.
func (v *Vault) RewrapPackageHeader(h []byte, recoveryKey []byte) ([]byte, error) {
	if len(h) != PackageHeaderSize || !bytes.Equal(h[:8], []byte("VEYAPP01")) {
		return nil, errors.New("备份包格式或版本不支持")
	}
	key, err := v.aead.Open(nil, h[8:20], h[20:68], h[:8])
	if err != nil {
		return nil, errors.New("恢复密钥不匹配或包头已损坏")
	}
	defer clear(key)
	if len(recoveryKey) != 32 {
		return nil, errors.New("恢复密钥长度无效")
	}
	block, err := aes.NewCipher(recoveryKey)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	out := make([]byte, PackageHeaderSize)
	copy(out, h[:8])
	rand.Read(out[8:20])
	aead.Seal(out[20:20], out[8:20], key, out[:8])
	copy(out[68:], h[68:])
	return out, nil
}

// SealPackage encrypts a private staging buffer in place. The caller reserves
// the fixed VEYAPP01 header and the trailing GCM tag around its tar payload.
func (v *Vault) SealPackage(buf []byte) error {
	if len(buf) <= PackageHeaderSize+16 {
		return errors.New("empty package")
	}
	var key [32]byte
	defer clear(key[:])
	rand.Read(key[:])
	body, err := New(key[:])
	if err != nil {
		return err
	}
	h := buf[:PackageHeaderSize]
	copy(h, "VEYAPP01")
	rand.Read(h[8:20])
	rand.Read(h[68:])
	v.aead.Seal(h[20:20], h[8:20], key[:], h[:8])
	body.aead.Seal(buf[PackageHeaderSize:PackageHeaderSize], h[68:], buf[PackageHeaderSize:len(buf)-16], nil)
	return nil
}

// OpenPackage authenticates both keys and the entire body before any member
// is read. Only call this on a disposable copy, never a registered file.
func (v *Vault) OpenPackage(buf []byte) ([]byte, error) {
	if len(buf) <= PackageHeaderSize+16 || !bytes.Equal(buf[:8], []byte("VEYAPP01")) {
		return nil, errors.New("invalid package")
	}
	key, err := v.aead.Open(nil, buf[8:20], buf[20:68], buf[:8])
	if err != nil {
		return nil, err
	}
	defer clear(key)
	body, err := New(key)
	if err != nil {
		return nil, err
	}
	return body.aead.Open(buf[PackageHeaderSize:PackageHeaderSize], buf[68:80], buf[PackageHeaderSize:], nil)
}
