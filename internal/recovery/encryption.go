package recovery

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"io"
)

const chunkBytes = 1 << 20

var bundleMagic = []byte("KubeOrch backup v1\n")

func bundleCipher(key, salt []byte) (cipher.AEAD, error) {
	if len(key) != 32 || len(salt) != 32 {
		return nil, ErrInvalid
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(bundleMagic)
	_, _ = mac.Write(salt)
	block, err := aes.NewCipher(mac.Sum(nil))
	if err != nil {
		return nil, ErrInvalid
	}
	return cipher.NewGCM(block)
}
func chunkAAD(salt []byte, sequence, size uint32) []byte {
	raw := append(append([]byte{}, bundleMagic...), salt...)
	var number [8]byte
	binary.BigEndian.PutUint32(number[:4], sequence)
	binary.BigEndian.PutUint32(number[4:], size)
	return append(raw, number[:]...)
}
func encryptStream(dst io.Writer, src io.Reader, key []byte) error {
	salt := make([]byte, 32)
	if _, err := rand.Read(salt); err != nil {
		return ErrInvalid
	}
	aead, err := bundleCipher(key, salt)
	if err != nil {
		return err
	}
	if _, err = dst.Write(append(append([]byte{}, bundleMagic...), salt...)); err != nil {
		return ErrInvalid
	}
	buf := make([]byte, chunkBytes)
	var total int64
	var sequence uint32
	for {
		n, readErr := io.ReadFull(src, buf)
		if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
			return ErrInvalid
		}
		total += int64(n)
		if total > MaxBundleBytes {
			return ErrInvalid
		}
		var size [4]byte
		binary.BigEndian.PutUint32(size[:], uint32(n))
		nonce := make([]byte, aead.NonceSize())
		binary.BigEndian.PutUint32(nonce[len(nonce)-4:], sequence)
		sealed := aead.Seal(nil, nonce, buf[:n], chunkAAD(salt, sequence, uint32(n)))
		if _, err = dst.Write(size[:]); err != nil {
			return ErrInvalid
		}
		if _, err = dst.Write(sealed); err != nil {
			return ErrInvalid
		}
		if n == 0 {
			return nil
		}
		sequence++
		if sequence > uint32(MaxBundleBytes/chunkBytes)+1 {
			return ErrInvalid
		}
	}
}
func decryptStream(dst io.Writer, src io.Reader, key []byte) error {
	header := make([]byte, len(bundleMagic)+32)
	if _, err := io.ReadFull(src, header); err != nil || !hmac.Equal(header[:len(bundleMagic)], bundleMagic) {
		return ErrInvalid
	}
	salt := header[len(bundleMagic):]
	aead, err := bundleCipher(key, salt)
	if err != nil {
		return err
	}
	var total int64
	var sequence uint32
	for {
		var length [4]byte
		if _, err = io.ReadFull(src, length[:]); err != nil {
			return ErrInvalid
		}
		n := binary.BigEndian.Uint32(length[:])
		total += int64(n)
		if n > chunkBytes || total > MaxBundleBytes {
			return ErrInvalid
		}
		sealed := make([]byte, int(n)+aead.Overhead())
		if _, err = io.ReadFull(src, sealed); err != nil {
			return ErrInvalid
		}
		nonce := make([]byte, aead.NonceSize())
		binary.BigEndian.PutUint32(nonce[len(nonce)-4:], sequence)
		plain, err := aead.Open(nil, nonce, sealed, chunkAAD(salt, sequence, n))
		if err != nil {
			return ErrInvalid
		}
		if n == 0 {
			var one [1]byte
			n, err := src.Read(one[:])
			if n != 0 || err != io.EOF {
				return ErrInvalid
			}
			return nil
		}
		if _, err = dst.Write(plain); err != nil {
			return ErrInvalid
		}
		sequence++
		if sequence > uint32(MaxBundleBytes/chunkBytes)+1 {
			return ErrInvalid
		}
	}
}
