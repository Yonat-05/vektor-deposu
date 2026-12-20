// File: dugum/disk.go
// Author: TASK-1, TASK-2
// Purpose: DiskDepo, the durable Depo of a storage node (assignment section
//   5). Every record is appended to metin.dat and fsynced, then appended to
//   vektor.dat and fsynced; only after both fsyncs does Kaydet publish the
//   record to Getir, Ara and Sayi and return nil. On open, both files are
//   scanned side by side to rebuild the id -> offset index; at the first
//   damaged or mismatched record both are truncated, so record i of
//   metin.dat and record i of vektor.dat always have the same id.
//   File formats (little-endian):
//     metin.dat   [id uint64][length uint32][crc32 uint32][text bytes]
//     vektor.dat  [id uint64][384 x float32]   (1544 bytes per record)
// Imports:
//   - bufio: Reader for the sequential scan of both files
//   - encoding/binary: LittleEndian to encode and decode record fields
//   - errors: New, Is and Join for error values
//   - fmt: Errorf for wrapped errors
//   - hash/crc32: ChecksumIEEE for the text checksum
//   - io: ReadFull, Reader and NewSectionReader for reading records
//   - log: Printf to report what crash recovery cut
//   - math: MaxUint32 to bound the text length
//   - os: OpenFile, Open and File methods (Write, Sync, ReadAt, Truncate, Stat, Close)
//   - path/filepath: Join for the data file paths
//   - sync: Mutex and RWMutex for the two locks
//   - vektordeposu/vektor: Bayt, ErrBoyut and Sonuc
// Exports:
//   - AcDiskDepo
//   - DiskDepo
//   - DiskDepo.Ara
//   - DiskDepo.Getir
//   - DiskDepo.Kapat
//   - DiskDepo.Kaydet
//   - DiskDepo.Sayi
//   - ErrClosed

package dugum

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"sync"

	"vektordeposu/vektor"
)

// Data file names and record sizes. A metin.dat record is a textHeaderSize
// header (id uint64, length uint32, crc32 uint32) followed by the text. A
// vektor.dat record is always vectorRecordSize bytes (id uint64, then
// vektor.Bayt bytes of float32), so record i starts at byte
// i*vectorRecordSize.
// Author: TASK-1
const (
	textFileName     = "metin.dat"
	vectorFileName   = "vektor.dat"
	textHeaderSize   = 16
	vectorRecordSize = 8 + vektor.Bayt
)

// ErrClosed is returned by every DiskDepo method called after Kapat.
// Author: TASK-1, TASK-2
var ErrClosed = errors.New("disk store is closed")

// Errors for records that cannot be stored or files that cannot be read.
// The first four mean damaged data, which recovery cuts (see isDamage).
// errTornRecord: a metin.dat record is incomplete.
// errChecksumMismatch: a text does not match its crc32.
// errDuplicateID: an id appears twice in metin.dat.
// errFilesDisagree: a text has no complete vector record with the same id,
// or vektor.dat has more records than metin.dat.
// errTextTooLong: the text does not fit the uint32 length field.
// Author: TASK-1
var (
	errTornRecord       = errors.New("torn record")
	errChecksumMismatch = errors.New("checksum mismatch")
	errDuplicateID      = errors.New("duplicate id")
	errFilesDisagree    = errors.New("metin.dat and vektor.dat disagree")
	errTextTooLong      = errors.New("text is longer than 4 GiB")
)

// DiskDepo stores records durably in metin.dat and vektor.dat.
//
// Locking rules:
//   - writeMutex serializes Kaydet. Lock order is always writeMutex, then
//     stateLock; never the reverse.
//   - textOffsetByID, publishedCount and closed are written only while
//     holding BOTH locks, so Kaydet may read them holding writeMutex alone,
//     and Ara/Getir may read them holding stateLock.RLock alone.
//   - vectorMapping is never touched by Kaydet. Ara grows it lazily under
//     stateLock.Lock alone (without writeMutex), and Kapat unmaps it while
//     holding both locks; it is read under stateLock.RLock.
//   - A record becomes visible only after both fsyncs: Kaydet then takes
//     stateLock.Lock and updates textOffsetByID and publishedCount together.
//
// Author: TASK-1, TASK-2
type DiskDepo struct {
	// directory is the node's data directory holding both files.
	directory string
	// textFile is metin.dat, opened read-write with O_APPEND.
	textFile *os.File
	// vectorFile is vektor.dat, opened read-write with O_APPEND; TASK-2
	// maps it with mmap.
	vectorFile *os.File

	// writeMutex serializes Kaydet and guards the fields up to stateLock.
	writeMutex sync.Mutex
	// textFileSize is the byte offset where the next metin.dat record starts.
	textFileSize int64
	// vectorFileSize is the byte offset where the next vektor.dat record
	// starts; it always equals publishedCount*vectorRecordSize.
	vectorFileSize int64
	// writeFailure is set when a failed Kaydet could not be rolled back;
	// every later Kaydet returns it, and reopening the store recovers.
	writeFailure error

	// stateLock guards everything below (see the locking rules above).
	stateLock sync.RWMutex
	// textOffsetByID maps a published record id to the offset of its
	// metin.dat record header.
	textOffsetByID map[uint64]int64
	// publishedCount is the number of complete, fsynced records. Ara reads
	// only vectorMapping[:publishedCount*vectorRecordSize].
	publishedCount int
	// vectorMapping is the mmap of vektor.dat (owned by TASK-2), grown
	// lazily by Ara.
	vectorMapping []byte
	// closed is true after Kapat; every method then returns ErrClosed.
	closed bool
}

// AcDiskDepo opens (or creates) metin.dat and vektor.dat in directory,
// recovers from a crash (see recoverRecords) and rebuilds the id -> offset
// index. The directory is fsynced so that newly created files survive a
// power loss. It fails only on I/O errors, not on damaged records.
// Author: TASK-1
// Time: O(s) for s bytes in both files (one sequential read), plus three
// fsyncs.
// Space: O(r) for r records in the index.
// Syscalls: openat, fstat, pread64, ftruncate, fsync, close
func AcDiskDepo(directory string) (*DiskDepo, error) {
	textFile, err := openDataFile(directory, textFileName)
	if err != nil {
		return nil, err
	}
	vectorFile, err := openDataFile(directory, vectorFileName)
	if err != nil {
		return nil, errors.Join(err, textFile.Close())
	}
	store := &DiskDepo{
		directory:      directory,
		textFile:       textFile,
		vectorFile:     vectorFile,
		textOffsetByID: map[uint64]int64{},
	}
	openErr := store.recoverRecords()
	if openErr == nil {
		openErr = syncDirectory(directory)
	}
	if openErr != nil {
		return nil, errors.Join(openErr, textFile.Close(), vectorFile.Close())
	}
	return store, nil
}

// openDataFile opens fileName inside directory for reading and appending,
// creating it if it does not exist.
// Author: TASK-1
// Time: O(1).
// Space: O(1).
// Syscalls: openat
func openDataFile(directory, fileName string) (*os.File, error) {
	dataFile, err := os.OpenFile(filepath.Join(directory, fileName), os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", fileName, err)
	}
	return dataFile, nil
}

// syncDirectory fsyncs the directory itself, so that the directory entries
// of files created in it are durable.
// Author: TASK-1
// Time: O(1) plus one fsync.
// Space: O(1).
// Syscalls: openat, fsync, close
func syncDirectory(directory string) error {
	directoryHandle, err := os.Open(directory)
	if err != nil {
		return fmt.Errorf("open directory %s: %w", directory, err)
	}
	syncErr := directoryHandle.Sync()
	return errors.Join(syncErr, directoryHandle.Close())
}

// recoverRecords makes both files consistent after a crash and indexes
// their records. It keeps the longest prefix in which record i of metin.dat
// and record i of vektor.dat are both valid and have the same id, and
// truncates the rest of both files. A text without its vector is cut too:
// if it stayed in the index, a coordinator retry would get nil although the
// vector was never written. Cutting loses no confirmed record after a
// kill -9, because Kaydet returns nil only when both records are complete.
// A read error is returned without touching the files, so a disk problem
// cannot delete valid records. Both files are fsynced even when nothing is
// cut: a record may be complete in the page cache but not yet on disk, and
// a retry of its id returns nil without writing. A crash between the two
// truncations is harmless, because the next open finds the same prefix. It
// runs before the store is shared, so it takes no lock itself.
// Author: TASK-1
// Time: O(s) for s bytes in both files, plus two fsyncs.
// Space: O(r) for r records in the index.
// Syscalls: fstat, fstat, pread64, ftruncate, fsync, ftruncate, fsync
// (ftruncate only on damage)
func (store *DiskDepo) recoverRecords() error {
	textFileInfo, err := store.textFile.Stat()
	if err != nil {
		return fmt.Errorf("stat %s: %w", textFileName, err)
	}
	vectorFileInfo, err := store.vectorFile.Stat()
	if err != nil {
		return fmt.Errorf("stat %s: %w", vectorFileName, err)
	}
	foundTextSize := textFileInfo.Size()
	foundVectorSize := vectorFileInfo.Size()
	scanErr := store.indexMatchingRecords(foundTextSize, foundVectorSize)
	if scanErr != nil && !isDamage(scanErr) {
		return scanErr
	}
	if err := truncateAndSync(store.textFile, foundTextSize, store.textFileSize); err != nil {
		return fmt.Errorf("recover %s: %w", textFileName, err)
	}
	if err := truncateAndSync(store.vectorFile, foundVectorSize, store.vectorFileSize); err != nil {
		return fmt.Errorf("recover %s: %w", vectorFileName, err)
	}
	if scanErr != nil {
		log.Printf("recovery: kept %d records, cut %d bytes from %s and %d bytes from %s: %v",
			store.publishedCount,
			foundTextSize-store.textFileSize, textFileName,
			foundVectorSize-store.vectorFileSize, vectorFileName,
			scanErr)
	}
	return nil
}

// indexMatchingRecords reads both files from the start, one text record and
// one vector record at a time, and publishes every pair that is valid and
// has the same id. It stops at the first problem and returns it; the fields
// textFileSize and vectorFileSize then mark the end of the valid prefix. A
// record is published only after its vector was checked, so a text without
// a vector never enters the index. textSize and vectorSize are the sizes of
// the files on disk.
// Author: TASK-1
// Time: O(s) for s = textSize + vectorSize bytes.
// Space: O(r) for r records, plus two 1 MiB read buffers.
// Syscalls: pread64
func (store *DiskDepo) indexMatchingRecords(textSize, vectorSize int64) error {
	textReader := bufio.NewReaderSize(io.NewSectionReader(store.textFile, 0, textSize), 1<<20)
	vectorReader := bufio.NewReaderSize(io.NewSectionReader(store.vectorFile, 0, vectorSize), 1<<20)
	for store.textFileSize < textSize {
		id, recordSize, err := readTextRecord(textReader, textSize-store.textFileSize)
		if err != nil {
			return fmt.Errorf("%s: record at offset %d: %w", textFileName, store.textFileSize, err)
		}
		if _, alreadyIndexed := store.textOffsetByID[id]; alreadyIndexed {
			return fmt.Errorf("%s: id %d at offset %d: %w", textFileName, id, store.textFileSize, errDuplicateID)
		}
		if err := checkVectorRecord(vectorReader, vectorSize-store.vectorFileSize, id); err != nil {
			return fmt.Errorf("%s: record at offset %d: %w", vectorFileName, store.vectorFileSize, err)
		}
		store.publishRecord(id, recordSize)
	}
	if store.vectorFileSize < vectorSize {
		return fmt.Errorf("%s: no text for the record at offset %d: %w", vectorFileName, store.vectorFileSize, errFilesDisagree)
	}
	return nil
}

// readTextRecord reads the next metin.dat record from textReader, checks
// that it is complete (remainingBytes is what is left of the file) and that
// its crc32 matches, and returns its id and its size in bytes. The length is
// checked against remainingBytes before the text is allocated, so a corrupt
// length cannot cause a huge allocation.
// Author: TASK-1
// Time: O(n) for a text of n bytes.
// Space: O(n).
// Syscalls: none (reads come from the buffered reader)
func readTextRecord(textReader io.Reader, remainingBytes int64) (uint64, int64, error) {
	if remainingBytes < textHeaderSize {
		return 0, 0, errTornRecord
	}
	header := make([]byte, textHeaderSize)
	if _, err := io.ReadFull(textReader, header); err != nil {
		return 0, 0, err
	}
	id, textLength, checksum := decodeTextHeader(header)
	if int64(textLength) > remainingBytes-textHeaderSize {
		return 0, 0, errTornRecord
	}
	textBytes := make([]byte, textLength)
	if _, err := io.ReadFull(textReader, textBytes); err != nil {
		return 0, 0, err
	}
	if crc32.ChecksumIEEE(textBytes) != checksum {
		return 0, 0, errChecksumMismatch
	}
	return id, textHeaderSize + int64(textLength), nil
}

// checkVectorRecord reads the next vektor.dat record from vectorReader and
// returns errFilesDisagree unless it is complete (remainingBytes is what is
// left of the file) and its id is wantID. The format has no checksum for
// vectors, so the values themselves are not verified.
// Author: TASK-1
// Time: O(d) for d = vectorRecordSize.
// Space: O(d).
// Syscalls: none (reads come from the buffered reader)
func checkVectorRecord(vectorReader io.Reader, remainingBytes int64, wantID uint64) error {
	if remainingBytes < vectorRecordSize {
		return errFilesDisagree
	}
	record := make([]byte, vectorRecordSize)
	if _, err := io.ReadFull(vectorReader, record); err != nil {
		return err
	}
	if binary.LittleEndian.Uint64(record[0:8]) != wantID {
		return errFilesDisagree
	}
	return nil
}

// isDamage reports whether err means damaged data, which recovery may cut.
// Every other error (for example a failed read) returns false, so the files
// are not truncated when the cause is unknown.
// Author: TASK-1
// Time: O(1).
// Space: O(1).
// Syscalls: none
func isDamage(err error) bool {
	return errors.Is(err, errTornRecord) ||
		errors.Is(err, errChecksumMismatch) ||
		errors.Is(err, errDuplicateID) ||
		errors.Is(err, errFilesDisagree)
}

// truncateAndSync cuts dataFile from foundSize to validSize bytes if it is
// longer, and fsyncs it in every case.
// Author: TASK-1
// Time: O(1) plus one fsync.
// Space: O(1).
// Syscalls: ftruncate (only when cutting), fsync
func truncateAndSync(dataFile *os.File, foundSize, validSize int64) error {
	if foundSize > validSize {
		if err := dataFile.Truncate(validSize); err != nil {
			return err
		}
	}
	return dataFile.Sync()
}

// Kaydet stores one record durably, in the order the assignment fixes:
// the text record is appended to metin.dat and fsynced, then the vector
// record is appended to vektor.dat and fsynced, and only then is the
// record published and nil returned. Text goes first so that a vector on
// disk always has its text; a crash between the two fsyncs leaves only an
// unpublished text at the tail. An id that is already published returns
// nil without writing (a coordinator retry). If a write or fsync fails,
// both files are truncated back to their previous sizes, so a retry starts
// from a clean tail; if even that fails, the store refuses further writes.
// Author: TASK-1
// Time: O(n) for a text of n bytes, plus two fsyncs (milliseconds on disk).
// Space: O(n) for the encoded records.
// Syscalls: write, fsync, write, fsync (ftruncate only after a failure)
func (store *DiskDepo) Kaydet(id uint64, text string, vector []byte) error {
	if len(vector) != vektor.Bayt {
		return vektor.ErrBoyut
	}
	if uint64(len(text)) > math.MaxUint32 {
		return errTextTooLong
	}
	store.writeMutex.Lock()
	defer store.writeMutex.Unlock()
	if store.closed {
		return ErrClosed
	}
	if store.writeFailure != nil {
		return store.writeFailure
	}
	if _, alreadyStored := store.textOffsetByID[id]; alreadyStored {
		return nil
	}
	textRecord := encodeTextRecord(id, text)
	if err := store.appendBothRecords(textRecord, encodeVectorRecord(id, vector)); err != nil {
		return store.rollBackFailedWrite(err)
	}
	store.publishRecord(id, int64(len(textRecord)))
	return nil
}

// appendBothRecords appends textRecord to metin.dat and fsyncs it, then
// appends vectorRecord to vektor.dat and fsyncs it. The caller holds
// writeMutex.
// Author: TASK-1
// Time: O(n) for n record bytes, plus two fsyncs.
// Space: O(1).
// Syscalls: write, fsync, write, fsync
func (store *DiskDepo) appendBothRecords(textRecord, vectorRecord []byte) error {
	if err := appendAndSync(store.textFile, textRecord); err != nil {
		return fmt.Errorf("append to %s: %w", textFileName, err)
	}
	if err := appendAndSync(store.vectorFile, vectorRecord); err != nil {
		return fmt.Errorf("append to %s: %w", vectorFileName, err)
	}
	return nil
}

// appendAndSync writes record at the end of dataFile (opened with
// O_APPEND) and fsyncs it. File.Write returns an error on a short write.
// Author: TASK-1
// Time: O(n) for n record bytes, plus one fsync.
// Space: O(1).
// Syscalls: write, fsync
func appendAndSync(dataFile *os.File, record []byte) error {
	if _, err := dataFile.Write(record); err != nil {
		return err
	}
	return dataFile.Sync()
}

// rollBackFailedWrite truncates both files back to the sizes they had
// before the failed Kaydet and returns writeErr. If truncating fails, the
// files may hold a partial record, so writeFailure is set and every later
// Kaydet fails until the store is reopened. The caller holds writeMutex.
// Author: TASK-1
// Time: O(1).
// Space: O(1).
// Syscalls: ftruncate
func (store *DiskDepo) rollBackFailedWrite(writeErr error) error {
	truncateErr := errors.Join(
		store.textFile.Truncate(store.textFileSize),
		store.vectorFile.Truncate(store.vectorFileSize),
	)
	if truncateErr != nil {
		store.writeFailure = fmt.Errorf("disk store is unusable after a failed write: %w", errors.Join(writeErr, truncateErr))
		return store.writeFailure
	}
	return writeErr
}

// publishRecord makes a fully written record visible: it advances the file
// sizes and, under stateLock, adds the index entry and increments
// publishedCount together. The caller holds writeMutex, or is recovery,
// which runs before the store is shared.
// Author: TASK-1
// Time: O(1) amortized (one map insert).
// Space: O(1) amortized.
// Syscalls: none
func (store *DiskDepo) publishRecord(id uint64, textRecordSize int64) {
	textOffset := store.textFileSize
	store.textFileSize += textRecordSize
	store.vectorFileSize += vectorRecordSize
	store.stateLock.Lock()
	store.textOffsetByID[id] = textOffset
	store.publishedCount++
	store.stateLock.Unlock()
}

// Getir returns the text of id. found is false when id was never published.
// Author: TASK-1
// Time: O(n) for a text of n bytes.
// Space: O(n).
// Syscalls: pread64
func (store *DiskDepo) Getir(id uint64) (string, bool, error) {
	store.stateLock.RLock()
	defer store.stateLock.RUnlock()
	if store.closed {
		return "", false, ErrClosed
	}
	textOffset, found := store.textOffsetByID[id]
	if !found {
		return "", false, nil
	}
	text, err := store.readTextUnlocked(textOffset)
	if err != nil {
		return "", false, err
	}
	return text, true, nil
}

// readTextUnlocked reads the text of the record whose header starts at
// textOffset, with pread, and verifies its crc32. It takes no lock: the
// caller must hold stateLock (RLock is enough) so Kapat cannot close the
// file meanwhile. Getir and Ara both use it; Ara must never call Getir,
// because a second RLock deadlocks when a writer is waiting.
// Author: TASK-1
// Time: O(n) for a text of n bytes.
// Space: O(n).
// Syscalls: pread64, pread64
func (store *DiskDepo) readTextUnlocked(textOffset int64) (string, error) {
	header := make([]byte, textHeaderSize)
	if _, err := store.textFile.ReadAt(header, textOffset); err != nil {
		return "", fmt.Errorf("%s: read header at offset %d: %w", textFileName, textOffset, err)
	}
	_, textLength, checksum := decodeTextHeader(header)
	textBytes := make([]byte, textLength)
	if _, err := store.textFile.ReadAt(textBytes, textOffset+textHeaderSize); err != nil {
		return "", fmt.Errorf("%s: read text at offset %d: %w", textFileName, textOffset, err)
	}
	if crc32.ChecksumIEEE(textBytes) != checksum {
		return "", fmt.Errorf("%s: record at offset %d: %w", textFileName, textOffset, errChecksumMismatch)
	}
	return string(textBytes), nil
}

// Ara is written by TASK-2 (mmap search over vektor.dat). Until then it
// returns ErrYapilmadi, like the template stub.
// Author: TASK-1
// Time: O(1).
// Space: O(1).
// Syscalls: none
func (store *DiskDepo) Ara(_ []float32, _ int) ([]vektor.Sonuc, error) {
	return nil, ErrYapilmadi
}

// Sayi returns the number of published records; the node reports it to
// the coordinator with every heartbeat.
// Author: TASK-1
// Time: O(1).
// Space: O(1).
// Syscalls: none
func (store *DiskDepo) Sayi() int {
	store.stateLock.RLock()
	defer store.stateLock.RUnlock()
	return store.publishedCount
}

// Kapat closes both files. It takes both locks (writeMutex first), so it
// waits for a running Kaydet and for readers holding stateLock. After it,
// every method returns ErrClosed; a second Kapat returns nil. TASK-2 adds
// the munmap of vectorMapping here.
// Author: TASK-1
// Time: O(1).
// Space: O(1).
// Syscalls: close, close
func (store *DiskDepo) Kapat() error {
	store.writeMutex.Lock()
	defer store.writeMutex.Unlock()
	store.stateLock.Lock()
	defer store.stateLock.Unlock()
	if store.closed {
		return nil
	}
	store.closed = true
	store.vectorMapping = nil
	return errors.Join(store.textFile.Close(), store.vectorFile.Close())
}

// encodeTextRecord returns the metin.dat bytes of one record:
// [id uint64][length uint32][crc32 uint32][text], little-endian.
// Author: TASK-1
// Time: O(n) for a text of n bytes.
// Space: O(n).
// Syscalls: none
func encodeTextRecord(id uint64, text string) []byte {
	record := make([]byte, textHeaderSize+len(text))
	binary.LittleEndian.PutUint64(record[0:8], id)
	binary.LittleEndian.PutUint32(record[8:12], uint32(len(text)))
	copy(record[textHeaderSize:], text)
	binary.LittleEndian.PutUint32(record[12:16], crc32.ChecksumIEEE(record[textHeaderSize:]))
	return record
}

// decodeTextHeader splits a metin.dat header into id, text length and crc32.
// Author: TASK-1
// Time: O(1).
// Space: O(1).
// Syscalls: none
func decodeTextHeader(header []byte) (uint64, uint32, uint32) {
	return binary.LittleEndian.Uint64(header[0:8]),
		binary.LittleEndian.Uint32(header[8:12]),
		binary.LittleEndian.Uint32(header[12:16])
}

// encodeVectorRecord returns the vektor.dat bytes of one record:
// [id uint64][vector], where vector is vektor.Bayt (1536) bytes.
// Author: TASK-1
// Time: O(d) for d = vektor.Bayt.
// Space: O(d).
// Syscalls: none
func encodeVectorRecord(id uint64, vector []byte) []byte {
	record := make([]byte, vectorRecordSize)
	binary.LittleEndian.PutUint64(record[0:8], id)
	copy(record[8:], vector)
	return record
}
