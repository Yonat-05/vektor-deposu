// File: koordinator/catalog.go
// Author: TASK-4
// Purpose: On-disk format of katalog.log, the coordinator's append-only list
//   of every ADD that succeeded, and opening that file. This file holds the
//   64-byte file header and the 32-byte record, creating, casting and
//   validating both, opening or creating the file inside the data directory,
//   mapping it read-only, scanning its records, and appending a record
//   durably for each successful ADD.
//   All integers are stored in the byte order of the CPU, which is
//   little-endian on every machine the cluster runs on (x86-64 and ARM64).
// Imports:
//   - encoding/binary: LittleEndian to turn the random salt bytes into a uint64
//   - errors: New for the catalog errors and Is for matching errno values
//   - fmt: Sscanf to read the kernel version out of the release text
//   - hash/crc32: MakeTable, Checksum and Update for the CRC32C values
//   - sync: OnceValue so the kernel version is read only once, and RWMutex
//     to guard the catalog
//   - time: Now for the creation time stored in the header
//   - unsafe: Pointer, Slice, Sizeof and Alignof to view structs as raw bytes
//   - golang.org/x/sys/unix: the system calls and their constants
// Exports:
//   - none

package koordinator

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Sizes and fixed values of the katalog.log format.
const (
	// catalogFileName is the name of the catalog inside the data directory.
	catalogFileName = "katalog.log"
	// catalogHeaderMagic is the text "CATA.LOG" as it appears in a hex dump
	// of the first 8 bytes of the file.
	catalogHeaderMagic uint64 = 0x474F4C2E41544143
	// catalogFormatVersion changes whenever the layout of the file changes.
	catalogFormatVersion uint32 = 1
	// catalogRecordSize is the size of one record in bytes.
	catalogRecordSize = 32
	// catalogHeaderSize is the size of the file header in bytes.
	catalogHeaderSize = 64
	// catalogHeaderChecksummedSize is how many leading header bytes the
	// header CRC covers: everything except the CRC field itself.
	catalogHeaderChecksummedSize = 60
	// catalogHeaderReservedBytes is the zero padding that brings the header
	// to 64 bytes.
	catalogHeaderReservedBytes = 28
	// catalogRecordChecksumSize is how many leading record bytes hold the
	// chained CRC; the CRC covers the bytes after them.
	catalogRecordChecksumSize = 4
	// catalogRecordTypeAdd marks a record written for a successful ADD; 0
	// is a slot that was never written.
	catalogRecordTypeAdd uint8 = 1
	// catalogMaxNodeCount is how many node ids fit in one record.
	catalogMaxNodeCount = 4
	// catalogMmapSize is the size of the single read-only mapping (1 GiB,
	// room for about 33 million records). It only reserves address space.
	catalogMmapSize = 0x40000000
	// catalogFallocateSize is the step the file grows by (1 MiB, 32768
	// records).
	catalogFallocateSize = 0x00100000
	// catalogFilePermissions lets the owner read and write and others read.
	catalogFilePermissions = 0o644
)

// Errors of the catalog file format, named like the template's errors.
var (
	// errCatalogHeaderTooShort means the buffer or file holds fewer than 64
	// bytes.
	errCatalogHeaderTooShort = errors.New("CATALOG_HEADER_TOO_SHORT")
	// errCatalogHeaderInvalid means the header has a wrong magic, format
	// version, record size or CRC. The file must be left untouched.
	errCatalogHeaderInvalid = errors.New("CATALOG_HEADER_INVALID")
	// errCatalogHeaderMisaligned means the buffer does not start on an
	// address a catalogHeader may live at; the bytes themselves may be fine.
	errCatalogHeaderMisaligned = errors.New("CATALOG_HEADER_MISALIGNED")
	// errCatalogHeaderWriteShort means fewer than 64 header bytes reached
	// the file.
	errCatalogHeaderWriteShort = errors.New("CATALOG_HEADER_WRITE_SHORT")
	// errCatalogSaltUnavailable means the kernel gave no random bytes.
	errCatalogSaltUnavailable = errors.New("CATALOG_SALT_UNAVAILABLE")
	// errCatalogRecordTooShort means the buffer holds fewer than 32 bytes.
	errCatalogRecordTooShort = errors.New("CATALOG_RECORD_TOO_SHORT")
	// errCatalogRecordMisaligned means the buffer does not start on an
	// address a catalogRecord may live at; the bytes themselves may be fine.
	errCatalogRecordMisaligned = errors.New("CATALOG_RECORD_MISALIGNED")
	// errCatalogRecordReplicaCount means the replica count is not between 1
	// and the number of node ids a record can hold.
	errCatalogRecordReplicaCount = errors.New("CATALOG_RECORD_REPLICA_COUNT")
	// errCatalogRecordType means the record type is not ADD.
	errCatalogRecordType = errors.New("CATALOG_RECORD_TYPE")
	// errCatalogRecordWriteShort means fewer than 32 record bytes reached
	// the file.
	errCatalogRecordWriteShort = errors.New("CATALOG_RECORD_WRITE_SHORT")
	// errCatalogSyncFailed means an earlier fsync failed, so nobody knows
	// what is on disk; the coordinator must be restarted to find out.
	errCatalogSyncFailed = errors.New("CATALOG_SYNC_FAILED")
	// errCatalogFull means the next record would not fit in the mapping.
	errCatalogFull = errors.New("CATALOG_FULL")
)

// castagnoliTable is the CRC32C table; Go computes CRC32C with the CPU's
// CRC32 instruction when this table is used.
var castagnoliTable = crc32.MakeTable(crc32.Castagnoli)

// kernelSupportsOpenat2 reports whether the running kernel is new enough
// for the openat2 system call (Linux 5.6). The answer is read from uname
// once and remembered. It is a variable so that tests can force the openat
// fallback.
var kernelSupportsOpenat2 = sync.OnceValue(func() bool {
	var systemName unix.Utsname
	if unameError := unix.Uname(&systemName); unameError != nil {
		return false
	}
	return kernelReleaseSupportsOpenat2(unix.ByteSliceToString(systemName.Release[:]))
})

// Compile-time checks: the build fails if a struct below is not exactly as
// large as its on-disk form.
var (
	_ [catalogHeaderSize]byte = [unsafe.Sizeof(catalogHeader{})]byte{}
	_ [catalogRecordSize]byte = [unsafe.Sizeof(catalogRecord{})]byte{}
)

// catalogHeader is the first 64 bytes of katalog.log, written once when the
// file is created and never changed afterwards.
//
//	+-------+-----------------------------------+
//	| Bytes | Field                             |
//	+-------+-----------------------------------+
//	| 0-7   | Magic, the ASCII bytes CATA.LOG   |
//	| 8-11  | Format version                    |
//	| 12-15 | Record size (32)                  |
//	| 16-23 | Random salt, picked at creation   |
//	| 24-31 | Creation time                     |
//	| 32-59 | Reserved, zero                    |
//	| 60-63 | CRC32C of bytes 0-59              |
//	+-------+-----------------------------------+
//
// Author: TASK-4
type catalogHeader struct {
	// magic identifies the file as a catalog log.
	magic uint64
	// formatVersion is the layout version the file was written with.
	formatVersion uint32
	// recordSize is the size of each record in bytes.
	recordSize uint32
	// salt is a random number that feeds every record CRC through the
	// chain, so records of another or older file never validate here.
	salt uint64
	// creationTime is the Unix time in nanoseconds; kept for debugging.
	creationTime uint64
	// reserved is zero; room for future fields at an unchanged header size.
	reserved [catalogHeaderReservedBytes]uint8
	// headerCrc32c is the CRC32C of the 60 bytes before it and the
	// starting value of the record CRC chain.
	headerCrc32c uint32
}

// catalogRecord is one 32-byte entry of katalog.log, written once for each
// ADD that succeeded.
//
//	+-------+--------------------------------------------+
//	| Bytes | Field                                      |
//	+-------+--------------------------------------------+
//	| 0-3   | Chained CRC32C                             |
//	| 4     | Record type (1 = ADD, 0 = empty slot)      |
//	| 5     | Number of replicas (1-4)                   |
//	| 6-7   | Flags, zero for now                        |
//	| 8-15  | Record id                                  |
//	| 16-31 | Up to four node ids, same type as Uye.ID   |
//	+-------+--------------------------------------------+
//
// The node ids are the nodes that confirmed the write, not the ones the
// shard map suggested: a fallback node can differ from the map, and with
// the real nodes in the log, Getir after a restart needs only the catalog.
//
// Author: TASK-4
type catalogRecord struct {
	// chainedCrc32c is the CRC32C of bytes 4-31 of this record, continued
	// from the CRC of the record before it (the header CRC for the first).
	chainedCrc32c uint32
	// recordType is 1 for an ADD and 0 for a slot that was never written.
	recordType uint8
	// replicaCount is how many entries of nodeIDs are in use.
	replicaCount uint8
	// flags is zero; spare bits that also align recordID to 8 bytes.
	flags uint16
	// recordID is the id given in the ADD command.
	recordID uint64
	// nodeIDs are the nodes that hold a copy; only the first replicaCount
	// entries mean anything, because 0 can be a real node id.
	nodeIDs [catalogMaxNodeCount]uint32
}

// catalogView is the result of scanning a mapped katalog.log: the header
// and every valid record, both read straight from the mapping without
// copying.
// Author: TASK-4
type catalogView struct {
	// header points at the first 64 bytes of the mapping.
	header *catalogHeader
	// records are the valid records in file order; the slice lies over the
	// mapping, so it is read-only.
	records []catalogRecord
	// lastChecksum is the chained CRC of the last valid record, or the
	// header CRC when there are none; the next record chains from it.
	lastChecksum uint32
}

// retryInterrupted runs systemCall again for as long as it fails with
// EINTR, which means a signal interrupted it before it did any work, and
// returns its first other result.
// Author: TASK-4
// Time: O(1) per attempt; interruptions are rare.
// Space: O(1).
// Syscalls: whatever systemCall makes
func retryInterrupted(systemCall func() error) error {
	for {
		callError := systemCall()
		if !errors.Is(callError, unix.EINTR) {
			return callError
		}
	}
}

// kernelReleaseSupportsOpenat2 reports whether a kernel release text such
// as "6.8.0-45-generic" names Linux 5.6 or newer, the first version with
// openat2. A text it cannot read counts as too old.
// Author: TASK-4
// Time: O(n) in the length of the text.
// Space: O(1).
// Syscalls: none
func kernelReleaseSupportsOpenat2(kernelRelease string) bool {
	var majorVersion, minorVersion int
	if _, scanError := fmt.Sscanf(kernelRelease, "%d.%d", &majorVersion, &minorVersion); scanError != nil {
		return false
	}
	return majorVersion > 5 || (majorVersion == 5 && minorVersion >= 6)
}

// castMemToHeaderUnchecked views the start of headerBytes as a catalogHeader
// without copying. The caller must guarantee at least 64 bytes that start on
// an 8-byte boundary; castMemToHeader is the checked version.
// Author: TASK-4
// Time: O(1).
// Space: O(1); the result points into headerBytes.
// Syscalls: none
func castMemToHeaderUnchecked(headerBytes []byte) *catalogHeader {
	return (*catalogHeader)(unsafe.Pointer(&headerBytes[0]))
}

// castMemToHeader views the start of headerBytes as a catalogHeader without
// copying. It returns errCatalogHeaderTooShort for fewer than 64 bytes and
// errCatalogHeaderMisaligned when the buffer does not start on an 8-byte
// boundary, which the race detector would otherwise report as a panic. The
// pointer is valid; the header behind it still needs validateHeader.
// Author: TASK-4
// Time: O(1).
// Space: O(1); the result points into headerBytes.
// Syscalls: none
func castMemToHeader(headerBytes []byte) (*catalogHeader, error) {
	if len(headerBytes) < catalogHeaderSize {
		return nil, errCatalogHeaderTooShort
	}
	bufferAddress := uintptr(unsafe.Pointer(&headerBytes[0]))
	if bufferAddress&(unsafe.Alignof(catalogHeader{})-1) != 0 {
		return nil, errCatalogHeaderMisaligned
	}
	return castMemToHeaderUnchecked(headerBytes), nil
}

// headerAsBytes views a catalogHeader as its 64 on-disk bytes without
// copying.
// Author: TASK-4
// Time: O(1).
// Space: O(1); the result points into the header.
// Syscalls: none
func headerAsBytes(header *catalogHeader) []byte {
	return unsafe.Slice((*byte)(unsafe.Pointer(header)), catalogHeaderSize)
}

// calculateHeaderCrc32cUnchecked returns the CRC32C of the first 60 bytes of
// headerBytes. The caller must guarantee at least 60 bytes.
// Author: TASK-4
// Time: O(1); always 60 bytes.
// Space: O(1).
// Syscalls: none
func calculateHeaderCrc32cUnchecked(headerBytes []byte) uint32 {
	return crc32.Checksum(headerBytes[0:catalogHeaderChecksummedSize], castagnoliTable)
}

// validateHeader reports whether the header has the expected magic, format
// version and record size, and a CRC that matches its bytes.
// Author: TASK-4
// Time: O(1).
// Space: O(1).
// Syscalls: none
func validateHeader(header *catalogHeader) bool {
	if header.magic != catalogHeaderMagic || header.formatVersion != catalogFormatVersion || header.recordSize != catalogRecordSize {
		return false
	}
	return header.headerCrc32c == calculateHeaderCrc32cUnchecked(headerAsBytes(header))
}

// newCatalogHeader builds the header of a new katalog.log with a fresh
// random salt, the current time and a valid CRC. The salt comes from
// getrandom with no flags, so the kernel waits until its random pool is
// ready.
// Author: TASK-4
// Time: O(1).
// Space: O(1).
// Syscalls: getrandom; clock_gettime only on systems without a vDSO clock
func newCatalogHeader() (*catalogHeader, error) {
	var saltBytes [8]byte
	var readCount int
	readError := retryInterrupted(func() error {
		var callError error
		readCount, callError = unix.Getrandom(saltBytes[:], 0)
		return callError
	})
	if readError != nil || readCount != len(saltBytes) {
		return nil, errCatalogSaltUnavailable
	}
	header := &catalogHeader{
		magic:         catalogHeaderMagic,
		formatVersion: catalogFormatVersion,
		recordSize:    catalogRecordSize,
		salt:          binary.LittleEndian.Uint64(saltBytes[:]),
		creationTime:  uint64(time.Now().UnixNano()),
	}
	header.headerCrc32c = calculateHeaderCrc32cUnchecked(headerAsBytes(header))
	return header, nil
}

// recordAsBytes views a catalogRecord as its 32 on-disk bytes without
// copying. It does not check that the record is valid.
// Author: TASK-4
// Time: O(1).
// Space: O(1); the result points into the record.
// Syscalls: none
func recordAsBytes(record *catalogRecord) []byte {
	return unsafe.Slice((*byte)(unsafe.Pointer(record)), catalogRecordSize)
}

// calculateRecordCrc32c returns the chained CRC32C of a record: the CRC of
// its bytes 4-31, continued from previousChecksum.
// Author: TASK-4
// Time: O(1); always 28 bytes.
// Space: O(1).
// Syscalls: none
func calculateRecordCrc32c(previousChecksum uint32, record *catalogRecord) uint32 {
	return crc32.Update(previousChecksum, castagnoliTable, recordAsBytes(record)[catalogRecordChecksumSize:])
}

// newCatalogRecord builds a valid record that chains from previousChecksum,
// the CRC of the record before it or of the header for the first record.
// It returns errCatalogRecordType unless recordType is ADD, and
// errCatalogRecordReplicaCount unless replicaCount is between 1 and 4.
// Author: TASK-4
// Time: O(1).
// Space: O(1).
// Syscalls: none
func newCatalogRecord(previousChecksum uint32, recordType, replicaCount uint8, recordID uint64, nodeIDs [catalogMaxNodeCount]uint32) (*catalogRecord, error) {
	if recordType != catalogRecordTypeAdd {
		return nil, errCatalogRecordType
	}
	if replicaCount < 1 || replicaCount > catalogMaxNodeCount {
		return nil, errCatalogRecordReplicaCount
	}
	record := &catalogRecord{recordType: recordType, replicaCount: replicaCount, recordID: recordID, nodeIDs: nodeIDs}
	record.chainedCrc32c = calculateRecordCrc32c(previousChecksum, record)
	return record, nil
}

// castMemToRecordUnchecked views the start of recordBytes as a
// catalogRecord without copying. The caller must guarantee at least 32
// bytes that start on an 8-byte boundary; castMemToRecord is the checked
// version.
// Author: TASK-4
// Time: O(1).
// Space: O(1); the result points into recordBytes.
// Syscalls: none
func castMemToRecordUnchecked(recordBytes []byte) *catalogRecord {
	return (*catalogRecord)(unsafe.Pointer(&recordBytes[0]))
}

// castMemToRecord views the start of recordBytes as a catalogRecord without
// copying. It returns errCatalogRecordTooShort for fewer than 32 bytes and
// errCatalogRecordMisaligned when the buffer does not start on an 8-byte
// boundary. The pointer is valid; the record behind it still needs
// validateCatalogRecord.
// Author: TASK-4
// Time: O(1).
// Space: O(1); the result points into recordBytes.
// Syscalls: none
func castMemToRecord(recordBytes []byte) (*catalogRecord, error) {
	if len(recordBytes) < catalogRecordSize {
		return nil, errCatalogRecordTooShort
	}
	bufferAddress := uintptr(unsafe.Pointer(&recordBytes[0]))
	if bufferAddress&(unsafe.Alignof(catalogRecord{})-1) != 0 {
		return nil, errCatalogRecordMisaligned
	}
	return castMemToRecordUnchecked(recordBytes), nil
}

// validateCatalogRecord reports whether the record is an ADD with 1 to 4
// replicas, zero flags and a CRC that chains from previousChecksum. An
// empty slot and a half-written record both report false.
// Author: TASK-4
// Time: O(1).
// Space: O(1).
// Syscalls: none
func validateCatalogRecord(previousChecksum uint32, record *catalogRecord) bool {
	if record.recordType != catalogRecordTypeAdd || record.replicaCount < 1 || record.replicaCount > catalogMaxNodeCount || record.flags != 0 {
		return false
	}
	return record.chainedCrc32c == calculateRecordCrc32c(previousChecksum, record)
}

// openWithFallback opens path relative to directoryFD with openat2, which
// honors the resolve rules in openHow. On a kernel without openat2, or
// where a sandbox forbids it (ENOSYS or EPERM), it falls back to openat
// with the same flags plus fallbackFlags.
// Author: TASK-4
// Time: O(1) besides the kernel's path lookup.
// Space: O(1).
// Syscalls: openat2, or openat as the fallback
func openWithFallback(directoryFD int, path string, openHow *unix.OpenHow, fallbackFlags int) (int, error) {
	openedFD := -1
	if kernelSupportsOpenat2() {
		openError := retryInterrupted(func() error {
			var callError error
			openedFD, callError = unix.Openat2(directoryFD, path, openHow)
			return callError
		})
		if !errors.Is(openError, unix.ENOSYS) && !errors.Is(openError, unix.EPERM) {
			return openedFD, openError
		}
	}
	openError := retryInterrupted(func() error {
		var callError error
		openedFD, callError = unix.Openat(directoryFD, path, int(openHow.Flags)|fallbackFlags, uint32(openHow.Mode))
		return callError
	})
	return openedFD, openError
}

// openCatalogParentDir opens the data directory that holds katalog.log.
// The path comes from the configuration, so it may be absolute or pass
// through symbolic links; only the magic links under /proc are refused.
// Author: TASK-4
// Time: O(1) besides the kernel's path lookup.
// Space: O(1).
// Syscalls: openat2, or openat as the fallback
func openCatalogParentDir(dataDirectoryPath string) (int, error) {
	directoryHow := unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_NO_MAGICLINKS,
	}
	return openWithFallback(unix.AT_FDCWD, dataDirectoryPath, &directoryHow, 0)
}

// openCatalog opens katalog.log inside the directory behind directoryFD,
// creating it when it is missing and never emptying an existing one. The
// file must be a real file in that directory: a symbolic link is refused
// with ELOOP.
// Author: TASK-4
// Time: O(1).
// Space: O(1).
// Syscalls: openat2, or openat as the fallback
func openCatalog(directoryFD int) (int, error) {
	fileHow := unix.OpenHow{
		Flags:   unix.O_RDWR | unix.O_CREAT | unix.O_CLOEXEC,
		Mode:    catalogFilePermissions,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS,
	}
	return openWithFallback(directoryFD, catalogFileName, &fileHow, unix.O_NOFOLLOW)
}

// syncFD forces everything written to the descriptor onto the disk. After
// a failure the data may or may not be on disk and a second call proves
// nothing, so the caller must give up and must not try again.
// Author: TASK-4
// Time: O(1) calls; the duration depends on the disk.
// Space: O(1).
// Syscalls: fsync
func syncFD(fileFD int) error {
	return retryInterrupted(func() error { return unix.Fsync(fileFD) })
}

// growCatalogFile makes the file at least newSize bytes long, with the new
// bytes reading as zero. It reserves the disk blocks with fallocate, and
// on a filesystem without fallocate it only extends the size.
// Author: TASK-4
// Time: O(1) calls; the duration depends on the filesystem.
// Space: O(1).
// Syscalls: fallocate, or ftruncate as the fallback
func growCatalogFile(fileFD int, newSize uint64) error {
	growError := retryInterrupted(func() error { return unix.Fallocate(fileFD, 0, 0, int64(newSize)) })
	if errors.Is(growError, unix.EOPNOTSUPP) {
		return retryInterrupted(func() error { return unix.Ftruncate(fileFD, int64(newSize)) })
	}
	return growError
}

// catalogFileNeedsHeader reports whether the file has no header yet: it is
// shorter than 64 bytes, or its first 64 bytes are all zero. Both are left
// behind when the coordinator dies while creating the file, before any
// record can exist. A header that is present but damaged reports false.
// Author: TASK-4
// Time: O(1).
// Space: O(1).
// Syscalls: pread64, unless the file is shorter than 64 bytes
func catalogFileNeedsHeader(fileFD int, fileSize int64) (bool, error) {
	if fileSize < catalogHeaderSize {
		return true, nil
	}
	var headerBytes [catalogHeaderSize]byte
	var readCount int
	readError := retryInterrupted(func() error {
		var callError error
		readCount, callError = unix.Pread(fileFD, headerBytes[:], 0)
		return callError
	})
	if readError != nil {
		return false, readError
	}
	if readCount != catalogHeaderSize {
		return false, errCatalogHeaderTooShort
	}
	return headerBytes == [catalogHeaderSize]byte{}, nil
}

// writeNewCatalogHeader writes a fresh header at the start of the file and
// forces it onto the disk.
// Author: TASK-4
// Time: O(1).
// Space: O(1).
// Syscalls: getrandom, pwrite64, fsync
func writeNewCatalogHeader(fileFD int) error {
	header, headerError := newCatalogHeader()
	if headerError != nil {
		return headerError
	}
	var writtenCount int
	writeError := retryInterrupted(func() error {
		var callError error
		writtenCount, callError = unix.Pwrite(fileFD, headerAsBytes(header), 0)
		return callError
	})
	if writeError != nil {
		return writeError
	}
	if writtenCount != catalogHeaderSize {
		return errCatalogHeaderWriteShort
	}
	return syncFD(fileFD)
}

// prepareCatalogFile brings a just opened katalog.log into a usable state
// and returns its size. A file without a header gets one, synced before
// anything else so that a crash leaves either no header or a complete one.
// A file smaller than one growth step is then grown to it. When a header
// was written, the directory is synced last so the new file's name
// survives a crash.
// Author: TASK-4
// Time: O(1).
// Space: O(1).
// Syscalls: fstat, pread64; for a new file also getrandom, pwrite64,
// fsync on the file and on the directory; fallocate when the file is small
func prepareCatalogFile(fileFD, directoryFD int) (uint64, error) {
	var fileStatus unix.Stat_t
	if statError := retryInterrupted(func() error { return unix.Fstat(fileFD, &fileStatus) }); statError != nil {
		return 0, statError
	}
	fileSize := fileStatus.Size
	needsHeader, headerCheckError := catalogFileNeedsHeader(fileFD, fileSize)
	if headerCheckError != nil {
		return 0, headerCheckError
	}
	if needsHeader {
		if writeError := writeNewCatalogHeader(fileFD); writeError != nil {
			return 0, writeError
		}
		fileSize = max(fileSize, catalogHeaderSize)
	}
	if fileSize < catalogFallocateSize {
		if growError := growCatalogFile(fileFD, catalogFallocateSize); growError != nil {
			return 0, growError
		}
		fileSize = catalogFallocateSize
	}
	if needsHeader {
		if syncError := syncFD(directoryFD); syncError != nil {
			return 0, syncError
		}
	}
	return uint64(fileSize), nil
}

// mmapCatalogFDUnchecked maps the file read-only and shared, so records
// written later through the descriptor show up in the mapping. The mapping
// is always catalogMmapSize long, far longer than the file: reading it past
// the end of the file kills the process with SIGBUS, so every reader must
// stay below the file size. The caller must pass an open descriptor.
// Author: TASK-4
// Time: O(1); no page is read until it is touched.
// Space: O(1) memory; 1 GiB of address space.
// Syscalls: mmap
func mmapCatalogFDUnchecked(fileFD int) ([]byte, error) {
	return unix.Mmap(fileFD, 0, catalogMmapSize, unix.PROT_READ, unix.MAP_SHARED)
}

// munmapCatalogUnchecked removes a mapping made by mmapCatalogFDUnchecked.
// The caller must make sure nothing still reads the mapping or a
// catalogView over it.
// Author: TASK-4
// Time: O(1).
// Space: O(1).
// Syscalls: munmap
func munmapCatalogUnchecked(mapping []byte) error {
	return unix.Munmap(mapping)
}

// openCatalogFiles opens or creates katalog.log in the data directory and
// maps it. It returns the file descriptor, which stays open for appending
// and syncing, the file size, and the read-only mapping. On an error
// nothing stays open. The directory is opened only for the duration of the
// call.
// Author: TASK-4
// Time: O(1).
// Space: O(1) memory; 1 GiB of address space for the mapping.
// Syscalls: openat2 or openat (twice), fstat, pread64, mmap, close; for a
// new file also getrandom, pwrite64, fallocate and fsync
func openCatalogFiles(dataDirectoryPath string) (fileFD int, fileSize uint64, mapping []byte, resultError error) {
	directoryFD, directoryError := openCatalogParentDir(dataDirectoryPath)
	if directoryError != nil {
		return -1, 0, nil, directoryError
	}
	defer func() { _ = unix.Close(directoryFD) }()
	openedFileFD, fileError := openCatalog(directoryFD)
	if fileError != nil {
		return -1, 0, nil, fileError
	}
	defer func() {
		if resultError != nil {
			_ = unix.Close(openedFileFD)
		}
	}()
	preparedSize, prepareError := prepareCatalogFile(openedFileFD, directoryFD)
	if prepareError != nil {
		return -1, 0, nil, prepareError
	}
	catalogMapping, mapError := mmapCatalogFDUnchecked(openedFileFD)
	if mapError != nil {
		return -1, 0, nil, mapError
	}
	return openedFileFD, preparedSize, catalogMapping, nil
}

// parseCatalog validates the header and walks the records of a mapped
// katalog.log. It returns how many records are valid, counted from the
// first one, and the CRC the next record must chain from. The first empty
// or failing slot is the end of the log and is not an error: it is where a
// crash cut the last write. Only bytes below fileSize are read.
// Author: TASK-4
// Time: O(n) for n records.
// Space: O(1).
// Syscalls: none; touching the mapping can cause page faults
func parseCatalog(mapping []byte, fileSize uint64) (recordCount uint64, lastChecksum uint32, parseError error) {
	if fileSize < catalogHeaderSize || uint64(len(mapping)) < fileSize {
		return 0, 0, errCatalogHeaderTooShort
	}
	header, castError := castMemToHeader(mapping)
	if castError != nil {
		return 0, 0, castError
	}
	if !validateHeader(header) {
		return 0, 0, errCatalogHeaderInvalid
	}
	lastChecksum = header.headerCrc32c
	for recordOffset := uint64(catalogHeaderSize); recordOffset+catalogRecordSize <= fileSize; recordOffset += catalogRecordSize {
		record := castMemToRecordUnchecked(mapping[recordOffset:])
		if !validateCatalogRecord(lastChecksum, record) {
			break
		}
		lastChecksum = record.chainedCrc32c
		recordCount++
	}
	return recordCount, lastChecksum, nil
}

// newCatalogView scans a mapped katalog.log and returns its header and its
// valid records, both lying over the mapping without a copy. It fails with
// errCatalogHeaderInvalid when the header is damaged.
// Author: TASK-4
// Time: O(n) for n records.
// Space: O(1); the view points into the mapping.
// Syscalls: none; touching the mapping can cause page faults
func newCatalogView(mapping []byte, fileSize uint64) (*catalogView, error) {
	recordCount, lastChecksum, parseError := parseCatalog(mapping, fileSize)
	if parseError != nil {
		return nil, parseError
	}
	view := &catalogView{header: castMemToHeaderUnchecked(mapping), lastChecksum: lastChecksum}
	if recordCount > 0 {
		view.records = unsafe.Slice((*catalogRecord)(unsafe.Pointer(&mapping[catalogHeaderSize])), recordCount)
	}
	return view, nil
}

// catalog is an open katalog.log: the file, its read-only mapping, the
// records found in it, and an index from record id to record. Every field
// is guarded by mutex.
// Author: TASK-4
type catalog struct {
	// mutex lets many readers or one appender in at a time.
	mutex sync.RWMutex
	// fileFD is the descriptor used for pwrite, fsync and fallocate.
	fileFD int
	// fileSize is the current size of the file in bytes. This process is
	// the only writer, so the value is tracked here and never read back.
	fileSize uint64
	// mapping is the read-only view of the file; only its first fileSize
	// bytes may be read.
	mapping []byte
	// view holds the header, the valid records and the CRC the next record
	// chains from.
	view catalogView
	// recordIndexByID gives the position in view.records of each record id.
	recordIndexByID map[uint64]uint32
	// syncFailed is set once an fsync fails; every later append is refused.
	syncFailed bool
}

// newCatalog builds a catalog from an opened and scanned katalog.log and
// fills the id index from the records in the view.
// Author: TASK-4
// Time: O(n) for n records.
// Space: O(n) for the index.
// Syscalls: none
func newCatalog(fileFD int, fileSize uint64, mapping []byte, view catalogView) *catalog {
	recordIndexByID := make(map[uint64]uint32, len(view.records))
	for recordIndex := range view.records {
		recordIndexByID[view.records[recordIndex].recordID] = uint32(recordIndex)
	}
	return &catalog{fileFD: fileFD, fileSize: fileSize, mapping: mapping, view: view, recordIndexByID: recordIndexByID}
}

// makeRoomLocked grows the file by one step when the record that ends at
// recordEnd does not fit, and returns errCatalogFull when it would not fit
// in the mapping either. The caller must hold the mutex for writing.
// Author: TASK-4
// Time: O(1).
// Space: O(1).
// Syscalls: fallocate or ftruncate, only when the file must grow
func (openedCatalog *catalog) makeRoomLocked(recordEnd uint64) error {
	if recordEnd <= openedCatalog.fileSize {
		return nil
	}
	if recordEnd > uint64(len(openedCatalog.mapping)) {
		return errCatalogFull
	}
	grownSize := openedCatalog.fileSize + catalogFallocateSize
	if growError := growCatalogFile(openedCatalog.fileFD, grownSize); growError != nil {
		return growError
	}
	openedCatalog.fileSize = grownSize
	return nil
}

// writeRecordLocked writes one record at writeOffset and forces it onto
// the disk. A failed fsync marks the catalog as failed, because the record
// may or may not be on disk and a second fsync would prove nothing. The
// caller must hold the mutex for writing.
// Author: TASK-4
// Time: O(1) calls; the duration depends on the disk.
// Space: O(1).
// Syscalls: pwrite64, fsync
func (openedCatalog *catalog) writeRecordLocked(record *catalogRecord, writeOffset uint64) error {
	var writtenCount int
	writeError := retryInterrupted(func() error {
		var callError error
		writtenCount, callError = unix.Pwrite(openedCatalog.fileFD, recordAsBytes(record), int64(writeOffset))
		return callError
	})
	if writeError != nil {
		return writeError
	}
	if writtenCount != catalogRecordSize {
		return errCatalogRecordWriteShort
	}
	if syncError := syncFD(openedCatalog.fileFD); syncError != nil {
		openedCatalog.syncFailed = true
		return syncError
	}
	return nil
}

// appendRecord adds the record of a successful ADD to katalog.log and
// returns only after it is on disk, so the caller may then answer OK.
// nodeIDs are the 1 to 4 nodes that confirmed the write. It returns
// errCatalogRecordReplicaCount for another number of nodes, ErrVar when
// the id is already in the catalog, and errCatalogSyncFailed after an
// earlier fsync failure. The memory state changes only after the fsync
// succeeded, so on any error the catalog is exactly as it was.
// Author: TASK-4
// Time: O(1) besides the fsync.
// Space: O(1); one more entry in the index.
// Syscalls: pwrite64, fsync; fallocate once per 32768 records
func (openedCatalog *catalog) appendRecord(recordID uint64, nodeIDs []uint32) error {
	if len(nodeIDs) < 1 || len(nodeIDs) > catalogMaxNodeCount {
		return errCatalogRecordReplicaCount
	}
	var recordNodeIDs [catalogMaxNodeCount]uint32
	copy(recordNodeIDs[:], nodeIDs)
	openedCatalog.mutex.Lock()
	defer openedCatalog.mutex.Unlock()
	if openedCatalog.syncFailed {
		return errCatalogSyncFailed
	}
	if _, alreadyStored := openedCatalog.recordIndexByID[recordID]; alreadyStored {
		return ErrVar
	}
	recordCount := uint64(len(openedCatalog.view.records))
	writeOffset := catalogHeaderSize + recordCount*catalogRecordSize
	if roomError := openedCatalog.makeRoomLocked(writeOffset + catalogRecordSize); roomError != nil {
		return roomError
	}
	record, recordError := newCatalogRecord(openedCatalog.view.lastChecksum, catalogRecordTypeAdd, uint8(len(nodeIDs)), recordID, recordNodeIDs)
	if recordError != nil {
		return recordError
	}
	if writeError := openedCatalog.writeRecordLocked(record, writeOffset); writeError != nil {
		return writeError
	}
	firstRecord := (*catalogRecord)(unsafe.Pointer(&openedCatalog.mapping[catalogHeaderSize]))
	openedCatalog.view.records = unsafe.Slice(firstRecord, recordCount+1)
	openedCatalog.view.lastChecksum = record.chainedCrc32c
	openedCatalog.recordIndexByID[recordID] = uint32(recordCount)
	return nil
}
