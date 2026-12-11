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
