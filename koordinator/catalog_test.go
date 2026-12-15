// File: koordinator/catalog_test.go
// Author: TASK-4
// Purpose: Tests for katalog.log: the header and record format, the byte
//   offset of every field, opening and creating the file with openat2 and
//   with the openat fallback, scanning records after a simulated crash,
//   and appending records, alone and from many goroutines at once.
// Imports:
//   - errors: Is for matching the catalog errors and errno values
//   - os: WriteFile and Symlink to prepare files for the open tests
//   - path/filepath: Join for paths inside the temporary directory
//   - sync: WaitGroup for the concurrent append test
//   - testing: T for the tests
//   - unsafe: Offsetof for the on-disk position of each field
//   - golang.org/x/sys/unix: Pwrite, Ftruncate, Close and ELOOP for the
//     file tests
// Exports:
//   - none

package koordinator

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

// TestNewCatalogHeaderIsValidOnDisk checks that a new header validates,
// starts with the readable magic text, and still validates after its bytes
// are copied into a separate buffer, as they are when read back from a file.
// Author: TASK-4
func TestNewCatalogHeaderIsValidOnDisk(testState *testing.T) {
	header, headerError := newCatalogHeader()
	if headerError != nil {
		testState.Fatal(headerError)
	}
	if !validateHeader(header) {
		testState.Fatal("a new header must validate")
	}
	fileBytes := make([]byte, catalogHeaderSize)
	copy(fileBytes, headerAsBytes(header))
	if string(fileBytes[0:8]) != "CATA.LOG" {
		testState.Fatalf("magic on disk is %q, want CATA.LOG", fileBytes[0:8])
	}
	loadedHeader, castError := castMemToHeader(fileBytes)
	if castError != nil {
		testState.Fatal(castError)
	}
	if !validateHeader(loadedHeader) || loadedHeader.salt != header.salt {
		testState.Fatal("the header changed between memory and its bytes")
	}
}

// TestValidateHeaderRejectsEveryDamagedField changes one field at a time
// and checks that the header no longer validates.
// Author: TASK-4
func TestValidateHeaderRejectsEveryDamagedField(testState *testing.T) {
	damageCases := map[string]func(header *catalogHeader){
		"magic":          func(header *catalogHeader) { header.magic++ },
		"format version": func(header *catalogHeader) { header.formatVersion++ },
		"record size":    func(header *catalogHeader) { header.recordSize++ },
		"salt":           func(header *catalogHeader) { header.salt++ },
		"creation time":  func(header *catalogHeader) { header.creationTime++ },
		"reserved":       func(header *catalogHeader) { header.reserved[27] = 1 },
		"crc":            func(header *catalogHeader) { header.headerCrc32c++ },
	}
	for caseName, damageHeader := range damageCases {
		header, headerError := newCatalogHeader()
		if headerError != nil {
			testState.Fatal(headerError)
		}
		damageHeader(header)
		if validateHeader(header) {
			testState.Errorf("a header with a damaged %s must not validate", caseName)
		}
	}
}

// TestCastMemToHeaderRejectsBadBuffers checks the two errors of the checked
// cast: a buffer that is too short and one that starts at an odd address.
// Author: TASK-4
func TestCastMemToHeaderRejectsBadBuffers(testState *testing.T) {
	if _, castError := castMemToHeader(make([]byte, catalogHeaderSize-1)); !errors.Is(castError, errCatalogHeaderTooShort) {
		testState.Errorf("short buffer: got %v, want %v", castError, errCatalogHeaderTooShort)
	}
	alignedBuffer := make([]byte, catalogHeaderSize+8)
	if _, castError := castMemToHeader(alignedBuffer[1:]); !errors.Is(castError, errCatalogHeaderMisaligned) {
		testState.Errorf("odd address: got %v, want %v", castError, errCatalogHeaderMisaligned)
	}
}

// TestCatalogFieldOffsetsMatchTheFileLayout pins every field to its byte
// offset, so reordering a field cannot silently change the file format.
// Author: TASK-4
func TestCatalogFieldOffsetsMatchTheFileLayout(testState *testing.T) {
	var header catalogHeader
	var record catalogRecord
	offsetCases := []struct {
		fieldName      string
		actualOffset   uintptr
		expectedOffset uintptr
	}{
		{"header.magic", unsafe.Offsetof(header.magic), 0},
		{"header.formatVersion", unsafe.Offsetof(header.formatVersion), 8},
		{"header.recordSize", unsafe.Offsetof(header.recordSize), 12},
		{"header.salt", unsafe.Offsetof(header.salt), 16},
		{"header.creationTime", unsafe.Offsetof(header.creationTime), 24},
		{"header.reserved", unsafe.Offsetof(header.reserved), 32},
		{"header.headerCrc32c", unsafe.Offsetof(header.headerCrc32c), 60},
		{"record.chainedCrc32c", unsafe.Offsetof(record.chainedCrc32c), 0},
		{"record.recordType", unsafe.Offsetof(record.recordType), 4},
		{"record.replicaCount", unsafe.Offsetof(record.replicaCount), 5},
		{"record.flags", unsafe.Offsetof(record.flags), 6},
		{"record.recordID", unsafe.Offsetof(record.recordID), 8},
		{"record.nodeIDs", unsafe.Offsetof(record.nodeIDs), 16},
	}
	for _, offsetCase := range offsetCases {
		if offsetCase.actualOffset != offsetCase.expectedOffset {
			testState.Errorf("%s is at byte %d, want %d", offsetCase.fieldName, offsetCase.actualOffset, offsetCase.expectedOffset)
		}
	}
}

// openTestCatalog opens the catalog in dataDirectory and registers the
// cleanup that unmaps and closes it when the test ends.
// Author: TASK-4
// Time: O(1).
// Space: O(1) memory; 1 GiB of address space for the mapping.
// Syscalls: those of openCatalogFiles; munmap and close at cleanup
func openTestCatalog(testState *testing.T, dataDirectory string) (int, uint64, []byte) {
	testState.Helper()
	fileFD, fileSize, mapping, openError := openCatalogFiles(dataDirectory)
	if openError != nil {
		testState.Fatal(openError)
	}
	testState.Cleanup(func() {
		if unmapError := munmapCatalogUnchecked(mapping); unmapError != nil {
			testState.Error(unmapError)
		}
		if closeError := unix.Close(fileFD); closeError != nil {
			testState.Error(closeError)
		}
	})
	return fileFD, fileSize, mapping
}

// writeTestRecords appends recordCount valid records with ids 100, 101, ...
// directly after the header, chaining from previousChecksum.
// Author: TASK-4
// Time: O(n) for n records.
// Space: O(1).
// Syscalls: pwrite64 once per record
func writeTestRecords(testState *testing.T, fileFD int, previousChecksum uint32, recordCount int) {
	testState.Helper()
	for recordIndex := range recordCount {
		record, recordError := newCatalogRecord(previousChecksum, catalogRecordTypeAdd, 2, uint64(100+recordIndex), [catalogMaxNodeCount]uint32{1, 2})
		if recordError != nil {
			testState.Fatal(recordError)
		}
		if _, writeError := unix.Pwrite(fileFD, recordAsBytes(record), int64(catalogHeaderSize+recordIndex*catalogRecordSize)); writeError != nil {
			testState.Fatal(writeError)
		}
		previousChecksum = record.chainedCrc32c
	}
}

// forEachOpenSystemCall runs testBody once with openat2 and once with the
// openat fallback forced, so both ways of opening stay tested.
// Author: TASK-4
// Time: O(1) besides testBody.
// Space: O(1).
// Syscalls: whatever testBody makes
func forEachOpenSystemCall(testState *testing.T, testBody func(subtestState *testing.T)) {
	testState.Helper()
	detectedSupport := kernelSupportsOpenat2
	testState.Cleanup(func() { kernelSupportsOpenat2 = detectedSupport })
	for caseName, supportsOpenat2 := range map[string]func() bool{"openat2": detectedSupport, "openat fallback": func() bool { return false }} {
		kernelSupportsOpenat2 = supportsOpenat2
		testState.Run(caseName, testBody)
	}
}

// TestKernelReleaseSupportsOpenat2 checks the version rule: Linux 5.6 or
// newer, and unreadable text counts as too old.
// Author: TASK-4
func TestKernelReleaseSupportsOpenat2(testState *testing.T) {
	releaseCases := map[string]bool{
		"5.6.0":                              true,
		"5.15.153.1-microsoft-standard-WSL2": true,
		"6.8.0-45-generic":                   true,
		"7.3.7-arch1-1":                      true,
		"5.5.19":                             false,
		"4.19.0":                             false,
		"":                                   false,
		"linux":                              false,
	}
	for kernelRelease, expectedSupport := range releaseCases {
		if kernelReleaseSupportsOpenat2(kernelRelease) != expectedSupport {
			testState.Errorf("release %q: want support %v", kernelRelease, expectedSupport)
		}
	}
}

// TestNewCatalogRecordRejectsBadInput checks the two errors of the record
// constructor and that a record it builds validates only on its own chain.
// Author: TASK-4
func TestNewCatalogRecordRejectsBadInput(testState *testing.T) {
	nodeIDs := [catalogMaxNodeCount]uint32{7, 8}
	if _, recordError := newCatalogRecord(1, 0, 2, 5, nodeIDs); !errors.Is(recordError, errCatalogRecordType) {
		testState.Errorf("type 0: got %v, want %v", recordError, errCatalogRecordType)
	}
	for _, replicaCount := range []uint8{0, catalogMaxNodeCount + 1} {
		if _, recordError := newCatalogRecord(1, catalogRecordTypeAdd, replicaCount, 5, nodeIDs); !errors.Is(recordError, errCatalogRecordReplicaCount) {
			testState.Errorf("replica count %d: got %v, want %v", replicaCount, recordError, errCatalogRecordReplicaCount)
		}
	}
	record, recordError := newCatalogRecord(1, catalogRecordTypeAdd, 2, 5, nodeIDs)
	if recordError != nil {
		testState.Fatal(recordError)
	}
	if !validateCatalogRecord(1, record) || validateCatalogRecord(2, record) {
		testState.Error("a record must validate on its own chain value and on no other")
	}
	if validateCatalogRecord(0, &catalogRecord{}) {
		testState.Error("an empty slot must not validate")
	}
}

// TestCastMemToRecordRejectsBadBuffers checks that exactly 32 bytes are
// enough and that a short or odd-address buffer gets the right error.
// Author: TASK-4
func TestCastMemToRecordRejectsBadBuffers(testState *testing.T) {
	alignedBuffer := make([]byte, catalogRecordSize+8)
	if _, castError := castMemToRecord(alignedBuffer[:catalogRecordSize]); castError != nil {
		testState.Errorf("32 bytes: got %v, want no error", castError)
	}
	if _, castError := castMemToRecord(alignedBuffer[:catalogRecordSize-1]); !errors.Is(castError, errCatalogRecordTooShort) {
		testState.Errorf("short buffer: got %v, want %v", castError, errCatalogRecordTooShort)
	}
	if _, castError := castMemToRecord(alignedBuffer[1:]); !errors.Is(castError, errCatalogRecordMisaligned) {
		testState.Errorf("odd address: got %v, want %v", castError, errCatalogRecordMisaligned)
	}
}

// TestOpenCatalogFilesCreatesThenReopens checks that a missing file is
// created with a valid header and no records, and that opening it again
// keeps that header.
// Author: TASK-4
func TestOpenCatalogFilesCreatesThenReopens(testState *testing.T) {
	forEachOpenSystemCall(testState, func(subtestState *testing.T) {
		dataDirectory := subtestState.TempDir()
		_, fileSize, mapping := openTestCatalog(subtestState, dataDirectory)
		if fileSize != catalogFallocateSize {
			subtestState.Fatalf("new file is %d bytes, want %d", fileSize, catalogFallocateSize)
		}
		createdView, viewError := newCatalogView(mapping, fileSize)
		if viewError != nil {
			subtestState.Fatal(viewError)
		}
		if len(createdView.records) != 0 || createdView.lastChecksum != createdView.header.headerCrc32c {
			subtestState.Fatal("a new catalog must be empty and chain from its header")
		}
		_, reopenedSize, reopenedMapping := openTestCatalog(subtestState, dataDirectory)
		reopenedView, reopenError := newCatalogView(reopenedMapping, reopenedSize)
		if reopenError != nil {
			subtestState.Fatal(reopenError)
		}
		if reopenedView.header.salt != createdView.header.salt {
			subtestState.Fatal("reopening must not write a new header")
		}
	})
}

// TestCatalogViewStopsAtTheFirstDamagedRecord writes three records, checks
// that all are read back, then damages the second and checks that only the
// first survives, as after a crash in the middle of a write.
// Author: TASK-4
func TestCatalogViewStopsAtTheFirstDamagedRecord(testState *testing.T) {
	fileFD, fileSize, mapping := openTestCatalog(testState, testState.TempDir())
	emptyView, viewError := newCatalogView(mapping, fileSize)
	if viewError != nil {
		testState.Fatal(viewError)
	}
	writeTestRecords(testState, fileFD, emptyView.lastChecksum, 3)
	fullView, fullError := newCatalogView(mapping, fileSize)
	if fullError != nil {
		testState.Fatal(fullError)
	}
	if len(fullView.records) != 3 || fullView.records[0].recordID != 100 || fullView.records[2].recordID != 102 {
		testState.Fatalf("want records 100, 101, 102, got %d records", len(fullView.records))
	}
	if fullView.lastChecksum != fullView.records[2].chainedCrc32c {
		testState.Fatal("the last checksum must be that of the last record")
	}
	if _, writeError := unix.Pwrite(fileFD, []byte{0xFF}, catalogHeaderSize+catalogRecordSize+8); writeError != nil {
		testState.Fatal(writeError)
	}
	damagedView, damagedError := newCatalogView(mapping, fileSize)
	if damagedError != nil {
		testState.Fatal(damagedError)
	}
	if len(damagedView.records) != 1 || damagedView.lastChecksum != damagedView.records[0].chainedCrc32c {
		testState.Fatalf("want only the first record to survive, got %d", len(damagedView.records))
	}
}

// TestOpenCatalogFilesGivesAZeroFileAHeader covers a coordinator that died
// while creating the file: an all-zero file is treated as new.
// Author: TASK-4
func TestOpenCatalogFilesGivesAZeroFileAHeader(testState *testing.T) {
	dataDirectory := testState.TempDir()
	if writeError := os.WriteFile(filepath.Join(dataDirectory, catalogFileName), make([]byte, 4096), catalogFilePermissions); writeError != nil {
		testState.Fatal(writeError)
	}
	_, fileSize, mapping := openTestCatalog(testState, dataDirectory)
	if _, viewError := newCatalogView(mapping, fileSize); viewError != nil {
		testState.Fatalf("an all-zero file must get a header, got %v", viewError)
	}
}

// TestDamagedHeaderIsReportedAndLeftAlone checks that a file with a broken
// header is not repaired or overwritten: the view fails and the bytes stay.
// Author: TASK-4
func TestDamagedHeaderIsReportedAndLeftAlone(testState *testing.T) {
	dataDirectory := testState.TempDir()
	damagedContent := make([]byte, 4096)
	copy(damagedContent, "not a catalog")
	catalogPath := filepath.Join(dataDirectory, catalogFileName)
	if writeError := os.WriteFile(catalogPath, damagedContent, catalogFilePermissions); writeError != nil {
		testState.Fatal(writeError)
	}
	_, fileSize, mapping := openTestCatalog(testState, dataDirectory)
	if _, viewError := newCatalogView(mapping, fileSize); !errors.Is(viewError, errCatalogHeaderInvalid) {
		testState.Fatalf("got %v, want %v", viewError, errCatalogHeaderInvalid)
	}
	contentAfterOpen, readError := os.ReadFile(catalogPath)
	if readError != nil {
		testState.Fatal(readError)
	}
	if string(contentAfterOpen[:13]) != "not a catalog" {
		testState.Fatal("a damaged header must not be overwritten")
	}
}

// TestOpenCatalogFilesRefusesASymbolicLink checks that katalog.log must be
// a real file in the data directory, with openat2 and with the fallback.
// Author: TASK-4
func TestOpenCatalogFilesRefusesASymbolicLink(testState *testing.T) {
	forEachOpenSystemCall(testState, func(subtestState *testing.T) {
		dataDirectory := subtestState.TempDir()
		if linkError := os.Symlink(filepath.Join(subtestState.TempDir(), "elsewhere"), filepath.Join(dataDirectory, catalogFileName)); linkError != nil {
			subtestState.Fatal(linkError)
		}
		if _, _, _, openError := openCatalogFiles(dataDirectory); !errors.Is(openError, unix.ELOOP) {
			subtestState.Fatalf("got %v, want %v", openError, unix.ELOOP)
		}
	})
}

// newTestCatalog opens the catalog in dataDirectory, scans it and returns
// the catalog built from it; the cleanup of openTestCatalog closes it.
// Author: TASK-4
// Time: O(n) for n records already in the file.
// Space: O(n) for the index.
// Syscalls: those of openCatalogFiles
func newTestCatalog(testState *testing.T, dataDirectory string) *catalog {
	testState.Helper()
	fileFD, fileSize, mapping := openTestCatalog(testState, dataDirectory)
	view, viewError := newCatalogView(mapping, fileSize)
	if viewError != nil {
		testState.Fatal(viewError)
	}
	return newCatalog(fileFD, fileSize, mapping, *view)
}

// TestAppendRecordSurvivesAReopen appends three records, checks the index
// and that the records are read from the mapping, then opens the file
// again and checks that the same records and index come back.
// Author: TASK-4
func TestAppendRecordSurvivesAReopen(testState *testing.T) {
	dataDirectory := testState.TempDir()
	firstCatalog := newTestCatalog(testState, dataDirectory)
	for recordIndex := range 3 {
		if appendError := firstCatalog.appendRecord(uint64(500+recordIndex), []uint32{uint32(recordIndex), 9}); appendError != nil {
			testState.Fatal(appendError)
		}
	}
	firstRecordAddress := uintptr(unsafe.Pointer(&firstCatalog.view.records[0]))
	if firstRecordAddress != uintptr(unsafe.Pointer(&firstCatalog.mapping[catalogHeaderSize])) {
		testState.Fatal("the records must be read from the mapping, not from a copy")
	}
	reopenedCatalog := newTestCatalog(testState, dataDirectory)
	for _, checkedCatalog := range []*catalog{firstCatalog, reopenedCatalog} {
		if len(checkedCatalog.view.records) != 3 {
			testState.Fatalf("want 3 records, got %d", len(checkedCatalog.view.records))
		}
		for recordIndex := range 3 {
			storedRecord := checkedCatalog.view.records[checkedCatalog.recordIndexByID[uint64(500+recordIndex)]]
			if storedRecord.recordID != uint64(500+recordIndex) || storedRecord.replicaCount != 2 || storedRecord.nodeIDs[0] != uint32(recordIndex) {
				testState.Fatalf("id %d maps to the wrong record: %+v", 500+recordIndex, storedRecord)
			}
		}
	}
}

// TestAppendRecordRefusesBadInput checks the errors of appendRecord and
// that a refused append leaves the catalog unchanged.
// Author: TASK-4
func TestAppendRecordRefusesBadInput(testState *testing.T) {
	openedCatalog := newTestCatalog(testState, testState.TempDir())
	if appendError := openedCatalog.appendRecord(1, []uint32{4, 5}); appendError != nil {
		testState.Fatal(appendError)
	}
	if appendError := openedCatalog.appendRecord(1, []uint32{6}); !errors.Is(appendError, ErrVar) {
		testState.Errorf("same id twice: got %v, want %v", appendError, ErrVar)
	}
	for _, nodeIDs := range [][]uint32{nil, {1, 2, 3, 4, 5}} {
		if appendError := openedCatalog.appendRecord(2, nodeIDs); !errors.Is(appendError, errCatalogRecordReplicaCount) {
			testState.Errorf("%d nodes: got %v, want %v", len(nodeIDs), appendError, errCatalogRecordReplicaCount)
		}
	}
	openedCatalog.syncFailed = true
	if appendError := openedCatalog.appendRecord(3, []uint32{1}); !errors.Is(appendError, errCatalogSyncFailed) {
		testState.Errorf("after a failed sync: got %v, want %v", appendError, errCatalogSyncFailed)
	}
	if len(openedCatalog.view.records) != 1 || len(openedCatalog.recordIndexByID) != 1 {
		testState.Fatal("a refused append must not change the catalog")
	}
}

// TestAppendRecordGrowsAFullFile shrinks the file until exactly one more
// record fits, then appends two: the second must grow the file by one
// step and both must be readable.
// Author: TASK-4
func TestAppendRecordGrowsAFullFile(testState *testing.T) {
	openedCatalog := newTestCatalog(testState, testState.TempDir())
	smallSize := uint64(catalogHeaderSize + catalogRecordSize)
	if truncateError := unix.Ftruncate(openedCatalog.fileFD, int64(smallSize)); truncateError != nil {
		testState.Fatal(truncateError)
	}
	openedCatalog.fileSize = smallSize
	for recordID := range uint64(2) {
		if appendError := openedCatalog.appendRecord(recordID, []uint32{1}); appendError != nil {
			testState.Fatal(appendError)
		}
	}
	if openedCatalog.fileSize != smallSize+catalogFallocateSize {
		testState.Fatalf("file size is %d, want %d", openedCatalog.fileSize, smallSize+catalogFallocateSize)
	}
	if openedCatalog.view.records[1].recordID != 1 {
		testState.Fatal("the record written after the growth is not readable")
	}
}

// TestAppendRecordFromManyGoroutines appends distinct ids from many
// goroutines while others try one shared id; every distinct id must be
// stored once, the shared id exactly once, and the chain must still
// validate. Run with -race, it also checks the locking.
// Author: TASK-4
func TestAppendRecordFromManyGoroutines(testState *testing.T) {
	const goroutineCount = 32
	const sharedRecordID = 1 << 40
	dataDirectory := testState.TempDir()
	openedCatalog := newTestCatalog(testState, dataDirectory)
	var waitGroup sync.WaitGroup
	sharedResults := make([]error, goroutineCount)
	for goroutineIndex := range goroutineCount {
		waitGroup.Add(1)
		go func() {
			defer waitGroup.Done()
			if appendError := openedCatalog.appendRecord(uint64(goroutineIndex), []uint32{1, 2}); appendError != nil {
				testState.Error(appendError)
			}
			sharedResults[goroutineIndex] = openedCatalog.appendRecord(sharedRecordID, []uint32{3})
		}()
	}
	waitGroup.Wait()
	sharedWinnerCount := 0
	for _, sharedResult := range sharedResults {
		if sharedResult == nil {
			sharedWinnerCount++
		} else if !errors.Is(sharedResult, ErrVar) {
			testState.Errorf("shared id: got %v, want nil or %v", sharedResult, ErrVar)
		}
	}
	if sharedWinnerCount != 1 {
		testState.Fatalf("the shared id was stored %d times, want 1", sharedWinnerCount)
	}
	reopenedCatalog := newTestCatalog(testState, dataDirectory)
	if len(reopenedCatalog.view.records) != goroutineCount+1 || len(reopenedCatalog.recordIndexByID) != goroutineCount+1 {
		testState.Fatalf("want %d records after reopening, got %d", goroutineCount+1, len(reopenedCatalog.view.records))
	}
}
