package filesafe

import (
	"encoding/base64"
	"encoding/binary"
	"slices"
	"syscall"
	"testing"
)

// nfs4FuzzSeeds are the shapes the NFSv4 parser has to have an answer for: the real captured
// lists, one entry of every kind, and the boundaries of the encoding itself.
func nfs4FuzzSeeds(f *testing.F) [][]byte {
	f.Helper()
	valid, err := base64.StdEncoding.DecodeString(
		nfs4Samples["dataset root, owned by a service account, mode 0770 with a named admin and a group grant"].b64,
	)
	if err != nil {
		f.Fatalf("decoding the fixture: %v", err)
	}
	seeds := [][]byte{
		{},
		valid,
		valid[:nfs4HeaderSize],         // a header with no entries
		valid[:nfs4HeaderSize-1],       // a truncated header
		valid[:len(valid)-1],           // one byte short of an entry
		append(slices.Clone(valid), 0), // one byte long
		binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, 0), 0xFFFFFFFF),    // count larger than body
		binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, 0), nfs4MaxACEs+1), // over the entry cap
		buildNFS4ACL(nfs4TypeAllow, 0, 0, nfs4WriteData, 4242),                              // a named user
		buildNFS4ACL(nfs4TypeAllow, nfs4FlagIdentifierGroup, 0, nfs4WriteData, 77),          // a named group
		buildNFS4ACL(nfs4TypeAllow, 0, nfs4WhoIsSpecial, nfs4WriteData, nfs4WhoEveryone),    // EVERYONE@
		buildNFS4ACL(nfs4TypeAllow, 0, nfs4WhoIsSpecial, nfs4WriteData, nfs4WhoGroup),       // GROUP@
		buildNFS4ACL(nfs4TypeAllow, 0, nfs4WhoIsSpecial, nfs4WriteData, nfs4WhoOwner),       // OWNER@
		buildNFS4ACL(nfs4TypeAllow, 0, nfs4WhoIsSpecial, nfs4WriteData, 4),                  // an unknown special principal
		buildNFS4ACL(nfs4TypeAllow, nfs4FlagInheritOnly, 0, nfs4WriteData, 4242),            // inherit-only
		buildNFS4ACL(nfs4TypeDeny, 0, 0, nfs4WriteData, 4242),                               // a deny entry
		buildNFS4ACL(9, 0, 0, nfs4WriteData, 4242),                                          // an unknown ace type
		buildNFS4ACL(nfs4TypeAllow, 0, 7, nfs4WriteData, 4242),                              // an unknown discriminator
		buildNFS4ACL(nfs4TypeAllow, 0, 0, nfs4WriteOwner, 4242),                             // a control grant only
		buildNFS4ACL(nfs4TypeAllow, 0, 0, 0xFFFFFFFF, 4242),                                 // every access bit
	}
	return seeds
}

// FuzzParseNFS4ACL pins the invariant the whole custody check rests on, against arbitrary
// bytes: a parse that reports no error must not report a writer set missing a principal the
// list grants write to. This parser reads untrusted binary input off a filesystem, and its
// answer decides whether a tree whose binary the consumer executes as root is trusted, so an
// under-report is not a smaller answer -- it is a clean verdict no call site can refuse on.
func FuzzParseNFS4ACL(f *testing.F) {
	for _, seed := range nfs4FuzzSeeds(f) {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, blob []byte) {
		const owningGid = 8888
		stat := &syscall.Stat_t{Gid: owningGid}

		writers, err := parseNFS4ACL(blob, stat, wantWrite)
		if err != nil {
			if len(writers) != 0 {
				t.Fatalf("parseNFS4ACL refused %x and still reported %v; a refusal must carry no writer set", blob, writers)
			}
			return
		}
		// The parser accepted the list, so its length claims agree with its header. Those
		// are what make the walk below safe, and a parser that accepted anything else
		// would be reading entries out of bytes that are not entries.
		if len(blob) < nfs4HeaderSize {
			t.Fatalf("parseNFS4ACL accepted %d bytes, which is shorter than the header", len(blob))
		}
		count := int(binary.BigEndian.Uint32(blob[4:8]))
		body := blob[nfs4HeaderSize:]
		if count > nfs4MaxACEs || len(body) != count*nfs4ACESize {
			t.Fatalf("parseNFS4ACL accepted a header claiming %d entries with %d bytes of body", count, len(body))
		}

		for i := range count {
			ace := body[i*nfs4ACESize : (i+1)*nfs4ACESize]
			aceType := binary.BigEndian.Uint32(ace[0:4])
			flag := binary.BigEndian.Uint32(ace[4:8])
			special := binary.BigEndian.Uint32(ace[8:12])
			mask := binary.BigEndian.Uint32(ace[12:16])
			id := binary.BigEndian.Uint32(ace[16:20])
			if aceType != nfs4TypeAllow || flag&nfs4FlagInheritOnly != 0 || mask&nfs4WriteMask == 0 {
				continue
			}
			var want principal
			switch {
			case special == 0 && flag&nfs4FlagIdentifierGroup != 0:
				want = principal{kind: principalGroup, id: int(id)}
			case special == 0:
				want = principal{kind: principalUser, id: int(id)}
			case id == nfs4WhoGroup:
				want = principal{kind: principalOwningGroup, id: owningGid}
			case id == nfs4WhoEveryone:
				want = principal{kind: principalEveryone}
			default:
				// OWNER@, whose ownership the caller checks itself. Every other
				// discriminator and special number is refused above, so nothing else
				// reaches here.
				continue
			}
			if !slices.Contains(writers, want) {
				t.Fatalf("parseNFS4ACL(%x, wantWrite) = %v with no error, but entry %d grants write to %v", blob, writers, i, want)
			}
		}

		controllers, ctlErr := parseNFS4ACL(blob, stat, wantControl)
		if ctlErr != nil {
			return
		}
		for _, c := range controllers {
			if !slices.Contains(writers, c) {
				t.Fatalf("parseNFS4Granted(%x, control) named %v, which the write question did not report in %v", blob, c, writers)
			}
		}
	})
}

// posixFuzzSeeds are the shapes the POSIX.1e parser has to have an answer for. The encoding
// carries no entry count, so the truncation cases matter more here than anywhere else: every
// length that is a multiple of the entry size is a well-formed SHORTER list.
func posixFuzzSeeds() [][]byte {
	const rwx, rw, rx = 7, 6, 5
	valid := encodePOSIXACL([]posixACLEntry{
		{tag: posixTagUserObj, perm: rwx, id: aclUndefinedID},
		{tag: posixTagUser, perm: rwx, id: 1234},
		{tag: posixTagGroupObj, perm: rw, id: aclUndefinedID},
		{tag: posixTagMask, perm: rwx, id: aclUndefinedID},
		{tag: posixTagOther, perm: rx, id: aclUndefinedID},
	})
	return [][]byte{
		{},
		valid,
		encodePOSIXACL(posixACLNamedUserUnderMask),
		valid[:posixACLHeaderSize],           // a header with no entries
		valid[:posixACLHeaderSize-1],         // a truncated header
		valid[:len(valid)-1],                 // one byte short of a whole entry
		append(slices.Clone(valid), 0),       // one byte long
		valid[:len(valid)-posixACLEntrySize], // a list truncated to whole entries
		append(binary.LittleEndian.AppendUint32(nil, posixACLVersion+1), valid[posixACLHeaderSize:]...), // an unsupported version
		append(binary.LittleEndian.AppendUint32(nil, posixACLVersion),
			make([]byte, (posixACLMaxEntries+1)*posixACLEntrySize)...), // over the entry cap
		encodePOSIXACL([]posixACLEntry{ // an unknown tag
			{tag: posixTagUserObj, perm: rwx, id: aclUndefinedID},
			{tag: 0x40, perm: rwx, id: 1234},
			{tag: posixTagGroupObj, perm: rx, id: aclUndefinedID},
			{tag: posixTagOther, perm: rx, id: aclUndefinedID},
		}),
		encodePOSIXACL([]posixACLEntry{ // two masks, which hide every named writer
			{tag: posixTagUserObj, perm: rwx, id: aclUndefinedID},
			{tag: posixTagMask, perm: rwx, id: aclUndefinedID},
			{tag: posixTagUser, perm: rwx, id: 1234},
			{tag: posixTagMask, perm: rx, id: aclUndefinedID},
			{tag: posixTagGroupObj, perm: rx, id: aclUndefinedID},
			{tag: posixTagOther, perm: rx, id: aclUndefinedID},
		}),
		encodePOSIXACL([]posixACLEntry{ // no mask at all, so nothing is capped
			{tag: posixTagUserObj, perm: rwx, id: aclUndefinedID},
			{tag: posixTagGroupObj, perm: rw, id: aclUndefinedID},
			{tag: posixTagOther, perm: rw, id: aclUndefinedID},
		}),
		encodePOSIXACL([]posixACLEntry{ // no owning-group entry
			{tag: posixTagUserObj, perm: rwx, id: aclUndefinedID},
			{tag: posixTagOther, perm: rx, id: aclUndefinedID},
		}),
	}
}

// FuzzParsePOSIXACL pins the same invariant for the dialect an ordinary Linux volume carries:
// a parse reporting no error must not omit a principal the list grants write to. It is the
// stronger of the two targets in one respect, because writersOf takes no mode floor for this
// dialect -- the mode's group bits are this list's mask -- so the writer set is the whole
// answer and an omission is invisible.
//
// The oracle states the two rules that make the dialect different: the mask is a ceiling on
// every named entry and on the owning group, and OTHER is not subject to it at all.
func FuzzParsePOSIXACL(f *testing.F) {
	for _, seed := range posixFuzzSeeds() {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, blob []byte) {
		const owningGid = 8888

		writers, err := parsePOSIXACL(blob, &syscall.Stat_t{Gid: owningGid}, wantWrite)
		if err != nil {
			if len(writers) != 0 {
				t.Fatalf("parsePOSIXACL refused %x and still reported %v; a refusal must carry no writer set", blob, writers)
			}
			return
		}
		if len(blob) < posixACLHeaderSize || (len(blob)-posixACLHeaderSize)%posixACLEntrySize != 0 {
			t.Fatalf("parsePOSIXACL accepted %d bytes, which is not a header followed by whole entries", len(blob))
		}
		if v := binary.LittleEndian.Uint32(blob[:posixACLHeaderSize]); v != posixACLVersion {
			t.Fatalf("parsePOSIXACL accepted version %d", v)
		}
		body := blob[posixACLHeaderSize:]

		// At most one mask, because a second one silently retires the first; absent, there
		// is no ceiling at all.
		mask, masks := uint16(0xFFFF), 0
		for i := 0; i < len(body); i += posixACLEntrySize {
			if binary.LittleEndian.Uint16(body[i:i+2]) == posixTagMask {
				mask, masks = binary.LittleEndian.Uint16(body[i+2:i+4]), masks+1
			}
		}
		if masks > 1 {
			t.Fatalf("parsePOSIXACL accepted %d mask entries, so the last one hid every writer under it", masks)
		}

		for i := 0; i < len(body); i += posixACLEntrySize {
			tag := binary.LittleEndian.Uint16(body[i : i+2])
			perm := binary.LittleEndian.Uint16(body[i+2 : i+4])
			id := binary.LittleEndian.Uint32(body[i+4 : i+8])
			var want principal
			switch {
			case tag == posixTagOther && perm&posixPermWrite != 0:
				// OTHER is outside the mask in POSIX.1e, however restrictive it is.
				want = principal{kind: principalEveryone}
			case perm&mask&posixPermWrite == 0:
				continue
			case tag == posixTagUser:
				want = principal{kind: principalUser, id: int(id)}
			case tag == posixTagGroup:
				want = principal{kind: principalGroup, id: int(id)}
			case tag == posixTagGroupObj:
				// The owning group, whose id the entry does not carry.
				want = principal{kind: principalOwningGroup, id: owningGid}
			default:
				// USER_OBJ and MASK name no writer of their own.
				continue
			}
			if !slices.Contains(writers, want) {
				t.Fatalf("parsePOSIXACL(%x, wantWrite) = %v with no error, but the entry at %d grants write to %v", blob, writers, i, want)
			}
		}
	})
}
