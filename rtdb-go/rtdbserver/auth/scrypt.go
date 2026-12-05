// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Package auth implements the credential primitives of the HTTP shell: the scrypt password hash
// (`scrypt$N$r$p$saltHex$hashHex`) and constant-time verification. It is the Go counterpart of
// rtdb-node/packages/server/src/auth.ts and follows RFC 7914 without any third-party dependency.
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math/bits"
	"strconv"
	"strings"
)

// Default scrypt parameters, identical to the reference implementation (§6.2.4 auth.passwordHash).
const (
	DefaultScryptN      = 16384
	DefaultScryptR      = 8
	DefaultScryptP      = 1
	DefaultScryptKeyLen = 64
	SaltBytes           = 16
)

// maxScryptMemory bounds the ROMix buffer (128 * N * r bytes) so a hostile hash cannot exhaust memory.
const maxScryptMemory = 64 * 1024 * 1024

// HashPassword derives a fresh 16-byte salt and returns the encoded password hash.
func HashPassword(password string) (string, error) {
	salt := make([]byte, SaltBytes)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("auth: generate salt: %w", err)
	}
	return HashPasswordWithSalt(password, salt)
}

// HashPasswordWithSalt encodes the scrypt hash of password with an explicit salt. The salt must not be
// empty; callers that need randomness should use HashPassword.
func HashPasswordWithSalt(password string, salt []byte) (string, error) {
	if len(salt) == 0 {
		return "", fmt.Errorf("auth: salt must not be empty")
	}
	derived, err := ScryptKey([]byte(password), salt, DefaultScryptN, DefaultScryptR, DefaultScryptP, DefaultScryptKeyLen)
	if err != nil {
		return "", err
	}
	return strings.Join([]string{
		"scrypt",
		strconv.Itoa(DefaultScryptN),
		strconv.Itoa(DefaultScryptR),
		strconv.Itoa(DefaultScryptP),
		hex.EncodeToString(salt),
		hex.EncodeToString(derived),
	}, "$"), nil
}

// VerifyPasswordHash reports whether password matches the encoded hash. Any parse or parameter error
// returns false, mirroring the reference implementation.
func VerifyPasswordHash(password string, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "scrypt" {
		return false
	}
	cost, err := strconv.Atoi(parts[1])
	if err != nil {
		return false
	}
	blockSize, err := strconv.Atoi(parts[2])
	if err != nil {
		return false
	}
	parallelization, err := strconv.Atoi(parts[3])
	if err != nil {
		return false
	}
	salt, err := hex.DecodeString(parts[4])
	if err != nil {
		return false
	}
	expected, err := hex.DecodeString(parts[5])
	if err != nil {
		return false
	}
	if len(salt) == 0 || len(expected) == 0 {
		return false
	}
	derived, err := ScryptKey([]byte(password), salt, cost, blockSize, parallelization, len(expected))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(derived, expected) == 1
}

// ScryptKey implements RFC 7914 scrypt with standard-library primitives only.
func ScryptKey(password []byte, salt []byte, n int, r int, p int, keyLen int) ([]byte, error) {
	if err := validateParams(n, r, p, keyLen); err != nil {
		return nil, err
	}
	blockBytes := 128 * r
	initial := pbkdf2SHA256(password, salt, 1, p*blockBytes)
	scratch := make([]byte, blockBytes)
	romixBuffer := make([]byte, n*blockBytes)
	mixed := make([]byte, blockBytes)
	for index := 0; index < p; index++ {
		copy(mixed, initial[index*blockBytes:(index+1)*blockBytes])
		romix(mixed, r, n, romixBuffer, scratch)
		copy(initial[index*blockBytes:], mixed)
	}
	return pbkdf2SHA256(password, initial, 1, keyLen), nil
}

func validateParams(n int, r int, p int, keyLen int) error {
	if n <= 1 || n&(n-1) != 0 {
		return fmt.Errorf("auth: scrypt N must be a power of two greater than 1 (got %d)", n)
	}
	if r < 1 {
		return fmt.Errorf("auth: scrypt r must be positive (got %d)", r)
	}
	if p < 1 {
		return fmt.Errorf("auth: scrypt p must be positive (got %d)", p)
	}
	if keyLen < 1 {
		return fmt.Errorf("auth: scrypt key length must be positive (got %d)", keyLen)
	}
	if r > (1<<30)/128 || p > (1<<30)/r {
		return fmt.Errorf("auth: scrypt r*p must stay below 2^30 (r=%d p=%d)", r, p)
	}
	if int64(128)*int64(r)*int64(n) > maxScryptMemory {
		return fmt.Errorf("auth: scrypt memory requirement exceeds %d bytes (N=%d r=%d)", maxScryptMemory, n, r)
	}
	return nil
}

// romix runs the sequential memory-hard mixing function over one 128*r-byte block.
func romix(block []byte, r int, n int, buffer []byte, scratch []byte) {
	blockBytes := 128 * r
	var state [16]uint32
	for index := 0; index < n; index++ {
		copy(buffer[index*blockBytes:(index+1)*blockBytes], block)
		blockMix(block, r, &state, scratch)
	}
	for index := 0; index < n; index++ {
		target := int(integerify(block, r) % uint64(n))
		v := buffer[target*blockBytes : (target+1)*blockBytes]
		for offset := range block {
			block[offset] ^= v[offset]
		}
		blockMix(block, r, &state, scratch)
	}
}

// blockMix applies BlockMix_{r,8}: Salsa20/8 over 2r 64-byte chunks, then the even/odd permutation.
func blockMix(block []byte, r int, state *[16]uint32, scratch []byte) {
	// X = the last 64-byte chunk of the previous BlockMix output, as 16 little-endian words.
	for word := 0; word < 16; word++ {
		state[word] = binary.LittleEndian.Uint32(block[(2*r-1)*64+word*4:])
	}
	for chunk := 0; chunk < 2*r; chunk++ {
		offset := chunk * 64
		for word := 0; word < 16; word++ {
			state[word] ^= binary.LittleEndian.Uint32(block[offset+word*4:])
		}
		salsa208(state)
		for word := 0; word < 16; word++ {
			binary.LittleEndian.PutUint32(scratch[offset+word*4:], state[word])
		}
	}
	// Y[0], Y[2], ..., Y[2r-2], Y[1], Y[3], ..., Y[2r-1]
	for chunk := 0; chunk < r; chunk++ {
		copy(block[chunk*64:(chunk+1)*64], scratch[(2*chunk)*64:(2*chunk+1)*64])
	}
	for chunk := 0; chunk < r; chunk++ {
		copy(block[(r+chunk)*64:(r+chunk+1)*64], scratch[(2*chunk+1)*64:(2*chunk+2)*64])
	}
}

// integerify returns the little-endian integer of the last 64-byte block (RFC 7914 §4).
func integerify(block []byte, r int) uint64 {
	return binary.LittleEndian.Uint64(block[(2*r-1)*64:])
}

// salsa208 applies the Salsa20/8 core in place.
func salsa208(state *[16]uint32) {
	x := *state
	rotate := bits.RotateLeft32
	for round := 0; round < 4; round++ {
		x[4] ^= rotate(x[0]+x[12], 7)
		x[8] ^= rotate(x[4]+x[0], 9)
		x[12] ^= rotate(x[8]+x[4], 13)
		x[0] ^= rotate(x[12]+x[8], 18)
		x[9] ^= rotate(x[5]+x[1], 7)
		x[13] ^= rotate(x[9]+x[5], 9)
		x[1] ^= rotate(x[13]+x[9], 13)
		x[5] ^= rotate(x[1]+x[13], 18)
		x[14] ^= rotate(x[10]+x[6], 7)
		x[2] ^= rotate(x[14]+x[10], 9)
		x[6] ^= rotate(x[2]+x[14], 13)
		x[10] ^= rotate(x[6]+x[2], 18)
		x[3] ^= rotate(x[15]+x[11], 7)
		x[7] ^= rotate(x[3]+x[15], 9)
		x[11] ^= rotate(x[7]+x[3], 13)
		x[15] ^= rotate(x[11]+x[7], 18)
		x[1] ^= rotate(x[0]+x[3], 7)
		x[2] ^= rotate(x[1]+x[0], 9)
		x[3] ^= rotate(x[2]+x[1], 13)
		x[0] ^= rotate(x[3]+x[2], 18)
		x[6] ^= rotate(x[5]+x[4], 7)
		x[7] ^= rotate(x[6]+x[5], 9)
		x[4] ^= rotate(x[7]+x[6], 13)
		x[5] ^= rotate(x[4]+x[7], 18)
		x[11] ^= rotate(x[10]+x[9], 7)
		x[8] ^= rotate(x[11]+x[10], 9)
		x[9] ^= rotate(x[8]+x[11], 13)
		x[10] ^= rotate(x[9]+x[8], 18)
		x[12] ^= rotate(x[15]+x[14], 7)
		x[13] ^= rotate(x[12]+x[15], 9)
		x[14] ^= rotate(x[13]+x[12], 13)
		x[15] ^= rotate(x[14]+x[13], 18)
	}
	for index := range state {
		state[index] = x[index] + (*state)[index]
	}
}

// pbkdf2SHA256 implements PBKDF2-HMAC-SHA256 (RFC 8018) with the scrypt caller's own block layout.
func pbkdf2SHA256(password []byte, salt []byte, iterations int, keyLen int) []byte {
	hashLen := sha256.Size
	blocks := (keyLen + hashLen - 1) / hashLen
	out := make([]byte, 0, blocks*hashLen)
	mac := hmac.New(sha256.New, password)
	unsigned := make([]byte, 4)
	for block := 1; block <= blocks; block++ {
		mac.Reset()
		mac.Write(salt)
		binary.BigEndian.PutUint32(unsigned, uint32(block))
		mac.Write(unsigned)
		current := mac.Sum(nil)
		accumulated := append([]byte(nil), current...)
		for round := 1; round < iterations; round++ {
			mac.Reset()
			mac.Write(current)
			current = mac.Sum(current[:0])
			for index := range accumulated {
				accumulated[index] ^= current[index]
			}
		}
		out = append(out, accumulated...)
	}
	return out[:keyLen]
}
