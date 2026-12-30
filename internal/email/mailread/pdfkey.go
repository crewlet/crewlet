package mailread

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rc4"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"math"
)

// pdfKey opens an encrypted PDF that needs no password: its writer wanted only that nobody
// copies from it or changes it, which viewers go by (ISO 32000-2, section 7.6). Banks and
// insurers send such ones. The ciphers are the ones that the files were written with.
type pdfKey struct {
	key           []byte
	streams, text pdfCipher
}

// pdfCipher is how the strings of a file, or its streams, are encrypted.
type pdfCipher int

const (
	pdfPlain pdfCipher = iota
	pdfRC4
	pdfAES    // with a key for each object
	pdfAES256 // with one for all
)

// pdfPad is what stands for a password that is not there (section 7.6.4.3, algorithm 2).
const pdfPad = "\x28\xbf\x4e\x5e\x4e\x75\x8a\x41\x64\x00\x4e\x56\xff\xfa\x01\x08\x2e\x2e\x00\xb6\xd0\x68\x3e\x80\x2f\x0c\xa9\xfe\x64\x53\x69\x7a"

// unlock finds the key of an encrypted file. It fails where that takes a password.
func (f *pdfFile) unlock() error {
	set := f.dict(f.trailer["Encrypt"])
	if set == nil || f.key != nil {
		return nil
	}
	text := func(name pdfName, length int) []byte {
		s, _ := f.get(set[name]).(pdfString)
		return append([]byte(s), make([]byte, length)...)[:length]
	}
	version, revision := f.number(set["V"]), f.number(set["R"])
	k := &pdfKey{streams: pdfRC4, text: pdfRC4}
	bits := f.number(set["Length"])
	switch {
	case f.name(set["Filter"]) != "Standard" || version < 1 || version > 5 || version == 3:
		return unreadLocked
	case version == 1:
		bits = 40
	case version >= 4:
		k.streams, k.text = f.cipherOf(set, "StmF"), f.cipherOf(set, "StrF")
		bits = 128
	case bits < 40 || bits > 128:
		bits = 40
	}
	if k.streams == pdfPlain && k.text == pdfPlain { // only the files in it are locked
		return nil
	}
	if version == 5 {
		// The user's password proves itself by one salt, and opens the key by another.
		user := text("U", 48)
		hash := func(salt []byte) []byte {
			if revision < 6 {
				sum := sha256.Sum256(salt)
				return sum[:]
			}
			return pdfHash(salt)
		}
		if !bytes.Equal(hash(user[32:40]), user[:32]) {
			return unreadLocked
		}
		block, err := aes.NewCipher(hash(user[40:]))
		if err != nil {
			return unreadLocked
		}
		k.key = text("UE", 32)
		cipher.NewCBCDecrypter(block, make([]byte, aes.BlockSize)).CryptBlocks(k.key, k.key)
		f.key = k
		return nil
	}
	var id pdfString
	if ids := f.list(f.trailer["ID"]); len(ids) > 0 {
		id, _ = ids[0].(pdfString)
	}
	permissions := binary.LittleEndian.AppendUint32(nil, uint32(int64(f.number(set["P"]))))
	secret := bytes.Join([][]byte{[]byte(pdfPad), text("O", 32), permissions, []byte(id)}, nil)
	if whole, ok := f.get(set["EncryptMetadata"]).(bool); ok && !whole && revision >= 4 {
		secret = binary.LittleEndian.AppendUint32(secret, math.MaxUint32)
	}
	length := int(bits) / 8
	sum := md5.Sum(secret)
	if revision >= 3 {
		for range 50 {
			sum = md5.Sum(sum[:length])
		}
	}
	k.key = bytes.Clone(sum[:length])
	proof, want := []byte(pdfPad), text("U", 32)
	if revision >= 3 {
		sum = md5.Sum(append(proof, id...))
		proof, want = sum[:], want[:md5.Size]
	}
	proof = withRC4(k.key, proof)
	if revision >= 3 {
		for i := range byte(19) {
			key := bytes.Clone(k.key)
			for at := range key {
				key[at] ^= i + 1
			}
			proof = withRC4(key, proof)
		}
	}
	if !bytes.Equal(proof, want) {
		return unreadLocked
	}
	f.key = k
	return nil
}

// cipherOf is the cipher that a setting names for the streams of a file or for its strings.
func (f *pdfFile) cipherOf(set pdfDict, setting pdfName) pdfCipher {
	switch f.name(f.dict(f.dict(set["CF"])[f.name(set[setting])])["CFM"]) {
	case "V2":
		return pdfRC4
	case "AESV2":
		return pdfAES
	case "AESV3":
		return pdfAES256
	}
	return pdfPlain
}

// pdfHash is what the newest files make of a salt and an empty password (algorithm 2.B).
func pdfHash(salt []byte) []byte {
	sum := sha256.Sum256(salt)
	key := sum[:]
	for round := 1; ; round++ {
		text := bytes.Repeat(key, 64)
		block, err := aes.NewCipher(key[:16])
		if err != nil {
			return nil
		}
		cipher.NewCBCEncrypter(block, key[16:32]).CryptBlocks(text, text)
		rest := 0
		for _, c := range text[:16] {
			rest += int(c)
		}
		switch rest % 3 {
		case 0:
			sum := sha256.Sum256(text)
			key = sum[:]
		case 1:
			sum := sha512.Sum384(text)
			key = sum[:]
		case 2:
			sum := sha512.Sum512(text)
			key = sum[:]
		}
		if round >= 64 && int(text[len(text)-1]) <= round-32 {
			return key[:32]
		}
	}
}

// open is data of an object as it was before it was encrypted.
func (k *pdfKey) open(how pdfCipher, id pdfID, data []byte) []byte {
	key := k.key
	if how == pdfRC4 || how == pdfAES {
		n, g := id.number, id.generation
		key = append(bytes.Clone(key), byte(n), byte(n>>8), byte(n>>16), byte(g), byte(g>>8))
		if how == pdfAES {
			key = append(key, "sAlT"...)
		}
		sum := md5.Sum(key)
		key = sum[:min(len(k.key)+5, len(sum))]
	}
	switch {
	case how == pdfPlain:
		return data
	case how == pdfRC4:
		return withRC4(key, data)
	case len(data) < 2*aes.BlockSize:
		return nil
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil
	}
	start := data[:aes.BlockSize]
	out := bytes.Clone(data[aes.BlockSize : len(data)-len(data)%aes.BlockSize])
	cipher.NewCBCDecrypter(block, start).CryptBlocks(out, out)
	if pad := int(out[len(out)-1]); pad <= aes.BlockSize {
		out = out[:len(out)-pad]
	}
	return out
}

func withRC4(key, data []byte) []byte {
	c, err := rc4.NewCipher(key)
	if err != nil {
		return nil
	}
	out := make([]byte, len(data))
	c.XORKeyStream(out, data)
	return out
}

// stream is what stands in a stream, opened. A table of places never was encrypted.
func (k *pdfKey) stream(s *pdfStream) []byte {
	if k == nil || s.id.number == 0 || s.dict["Type"] == pdfName("XRef") {
		return s.raw
	}
	return k.open(k.streams, s.id, s.raw)
}

// opened is a value of an object, in which every string is as it was before it was encrypted.
func (f *pdfFile) opened(v any, id pdfID) any {
	if f.key == nil || f.key.text == pdfPlain {
		return v
	}
	switch v := v.(type) {
	case pdfString:
		if !f.r.spend(150 + len(v)) { // which is what making the key for it takes
			return nil
		}
		return pdfString(f.key.open(f.key.text, id, []byte(v)))
	case []any:
		for i := range v {
			v[i] = f.opened(v[i], id)
		}
	case pdfDict:
		for name := range v {
			v[name] = f.opened(v[name], id)
		}
	case *pdfStream:
		f.opened(v.dict, id)
	}
	return v
}
