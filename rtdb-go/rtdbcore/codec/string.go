// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package codec

import "fmt"

// StringCodecID is the fixed codec id of the string encoding.
const StringCodecID uint8 = 7

const (
	stringModeDictionary byte = 0
	stringModeDirect     byte = 1
)

// EncodeString picks the smaller of the dictionary and direct layouts and prefixes it with the mode byte.
func EncodeString(values []string) ([]byte, error) {
	if len(values) == 0 {
		return []byte{}, nil
	}
	dictionary := encodeStringDictionary(values)
	direct := encodeStringDirect(values)
	if len(dictionary) <= len(direct) {
		return append([]byte{stringModeDictionary}, dictionary...), nil
	}
	return append([]byte{stringModeDirect}, direct...), nil
}

func encodeStringDictionary(values []string) []byte {
	indexByValue := make(map[string]int, len(values))
	dictionary := make([]string, 0, len(values))
	indexes := make([]int, len(values))
	for index, value := range values {
		dictionaryIndex, ok := indexByValue[value]
		if !ok {
			dictionaryIndex = len(dictionary)
			indexByValue[value] = dictionaryIndex
			dictionary = append(dictionary, value)
		}
		indexes[index] = dictionaryIndex
	}

	writer := newByteWriter(len(values) + len(dictionary)*4 + 32)
	writer.writeUvarint(uint64(len(dictionary)))
	for _, value := range dictionary {
		writer.writeUvarint(uint64(len(value)))
		writer.writeBytes([]byte(value))
	}
	for _, value := range indexes {
		writer.writeUvarint(uint64(value))
	}
	return writer.bytes()
}

func encodeStringDirect(values []string) []byte {
	writer := newByteWriter(len(values)*8 + 32)
	for _, value := range values {
		writer.writeUvarint(uint64(len(value)))
		writer.writeBytes([]byte(value))
	}
	return writer.bytes()
}

// DecodeString decodes count values produced by EncodeString.
func DecodeString(payload []byte, count int) ([]string, error) {
	out := make([]string, count)
	if count <= 0 {
		return out, nil
	}
	reader := newByteReader(payload)
	mode, err := reader.readByte()
	if err != nil {
		return nil, err
	}

	switch mode {
	case stringModeDirect:
		for index := 0; index < count; index++ {
			length, err := reader.readUvarint(8)
			if err != nil {
				return nil, err
			}
			raw, err := reader.readBytes(int(length))
			if err != nil {
				return nil, err
			}
			out[index] = string(raw)
		}
		return out, nil
	case stringModeDictionary:
		size, err := reader.readUvarint(8)
		if err != nil {
			return nil, err
		}
		dictionary := make([]string, int(size))
		for index := 0; index < int(size); index++ {
			length, err := reader.readUvarint(8)
			if err != nil {
				return nil, err
			}
			raw, err := reader.readBytes(int(length))
			if err != nil {
				return nil, err
			}
			dictionary[index] = string(raw)
		}
		for index := 0; index < count; index++ {
			dictionaryIndex, err := reader.readUvarint(8)
			if err != nil {
				return nil, err
			}
			if dictionaryIndex >= size {
				return nil, fmt.Errorf("codec: string dictionary index out of bounds (index=%d, size=%d)", dictionaryIndex, size)
			}
			out[index] = dictionary[dictionaryIndex]
		}
		return out, nil
	default:
		return nil, fmt.Errorf("codec: string encoding mode is invalid: %d", mode)
	}
}
