package rar

import (
	"encoding/binary"
	"hash/crc32"
	"slices"
)

// file is one entry of an archive built here, its content stored as it is.
type file struct {
	name, content string
	target        string // of a link
	link          uint64 // RAR 5's kind of a link
	size          uint64 // RAR 5: what it says to hold, when that is not so
	mode          uint32
	dir           bool
	packed        uint64 // RAR 5's account of how it is packed: the dictionary, the method and whether it is solid
	encrypted     bool   // says so, without being it
	second        bool   // RAR 4: began in another part
	unknown       bool   // names no size
}

const unixRegular = 0o100000

func vint(n uint64) []byte { return binary.AppendUvarint(nil, n) }

func join(parts ...[]byte) []byte { return slices.Concat(parts...) }

// block5 is a RAR 5 block: its checksum, its length, and its fields.
func block5(fields ...[]byte) []byte {
	body := join(fields...)
	body = join(vint(uint64(len(body))), body)
	return join(binary.LittleEndian.AppendUint32(nil, crc32.ChecksumIEEE(body)), body)
}

// rar5 is an archive by https://www.rarlab.com/technote.htm. more says that it goes on in another file.
func rar5(more uint64, files ...file) []byte {
	out := join(sig5, block5(vint(1), vint(0), vint(more)))
	for _, f := range files {
		flags, data := uint64(4), []byte(f.content) // 4: a CRC32 of the content follows
		if f.dir {
			flags |= 1
		}
		if f.unknown {
			flags |= 8
		}
		var extra []byte
		if f.link != 0 {
			rec := join(vint(5), vint(f.link), vint(0), vint(uint64(len(f.target))), []byte(f.target))
			extra = join(vint(uint64(len(rec))), rec)
		}
		if f.encrypted {
			rec := join(vint(1), vint(0), vint(0), []byte{15}, make([]byte, 32)) // AES-256, 2^15 rounds, salt, vector
			extra = join(extra, vint(uint64(len(rec))), rec)
		}
		sizes, blockFlags := vint(uint64(len(data))), uint64(2)
		if extra != nil {
			sizes, blockFlags = join(vint(uint64(len(extra))), sizes), 3
		}
		mode := uint64(f.mode)
		if f.mode&0o170000 == 0 {
			mode |= unixRegular
		}
		out = join(out, block5(vint(2), vint(blockFlags), sizes, vint(flags), vint(max(f.size, uint64(len(data)))), vint(mode),
			binary.LittleEndian.AppendUint32(nil, crc32.ChecksumIEEE(data)), vint(f.packed), vint(1),
			vint(uint64(len(f.name))), []byte(f.name), extra), data)
	}
	return join(out, block5(vint(5), vint(0), vint(more)))
}

// block4 is a block of the older form: 16 bits of a checksum, the kind, the flags and the length of the header.
func block4(kind byte, flags uint16, fields []byte) []byte {
	head := binary.LittleEndian.AppendUint16([]byte{kind}, flags)
	head = binary.LittleEndian.AppendUint16(head, uint16(7+len(fields)))
	head = append(head, fields...)
	return join(binary.LittleEndian.AppendUint16(nil, uint16(crc32.ChecksumIEEE(head))), head)
}

var end4 = block4(0x7b, 0x4000, nil)

// rar4 is an archive of the older form without a closing block. flags are those of the archive.
func rar4(flags uint16, files ...file) []byte {
	le := binary.LittleEndian
	out := join(sig4, block4(0x73, flags, make([]byte, 6)))
	for _, f := range files {
		data, bits, mode := []byte(f.content), uint16(hasData), f.mode
		if f.dir {
			bits, mode = bits|0xe0, mode|0o040000
		} else if mode&0o170000 == 0 {
			mode |= unixRegular
		}
		if f.encrypted {
			bits |= 4
		}
		if f.second {
			bits |= 1
		}
		b := le.AppendUint32(nil, uint32(len(data)))
		b = append(le.AppendUint32(b, uint32(len(data))), 3) // made on Unix
		b = le.AppendUint32(b, crc32.ChecksumIEEE(data))
		b = append(le.AppendUint32(b, 0x5a21_6000), 20, 0x30) // a DOS time, the version, stored
		b = le.AppendUint16(b, uint16(len(f.name)))
		b = append(le.AppendUint32(b, mode), f.name...)
		out = join(out, block4(kindFile, bits, b), data)
	}
	return out
}
