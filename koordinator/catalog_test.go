// File: koordinator/catalog_test.go
// Author: TASK-4
// Purpose: Tests for katalog.log: the header and record format, the byte
//   offset of every field, opening and creating the file with openat2 and
//   with the openat fallback, scanning records after a simulated crash,
//   appending records, alone and from many goroutines at once, the
//   reserve, commit and abort steps, erasing leftovers at open, lookup,
//   count and close, including use after close, a file cut or damaged at
//   every byte offset, a fuzz target for the scan, and benchmarks for
//   append, scan, index build and lookup.
// Imports:
//   - errors: Is for matching the catalog errors and errno values
//   - os: WriteFile and Symlink to prepare files for the open tests
//   - path/filepath: Join for paths inside the temporary directory
//   - sync: WaitGroup for the concurrent tests
//   - sync/atomic: Int32 to count the winners of a contested reservation
//   - slices: Equal to compare the node ids that lookup returns
//   - testing: T, F, B and TB for tests, fuzzing and benchmarks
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
	"slices"
	"sync"
	"sync/atomic"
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
func openTestCatalog(testState *testing.T, dataDirectory string) (fileFD int, fileSize uint64, mapping []byte) {
	testState.Helper()
	openedFD, openedSize, openedMapping, openError := openCatalogFiles(dataDirectory)
	if openError != nil {
		testState.Fatal(openError)
	}
	testState.Cleanup(func() {
		if unmapError := munmapCatalogUnchecked(openedMapping); unmapError != nil {
			testState.Error(unmapError)
		}
		if closeError := unix.Close(openedFD); closeError != nil {
			testState.Error(closeError)
		}
	})
	return openedFD, openedSize, openedMapping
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
func newTestCatalog(testState *testing.T, dataDirectory string) (scannedCatalog *catalog) {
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

// openTestCatalogAt opens the catalog in dataDirectory with openCatalogAt
// and registers the cleanup that closes it when the test ends; a test may
// also close it itself.
// Author: TASK-4
// Time: O(n) for n records already in the file.
// Space: O(n) for the index.
// Syscalls: those of openCatalogAt; those of close at cleanup
func openTestCatalogAt(testState *testing.T, dataDirectory string) (openedCatalog *catalog) {
	testState.Helper()
	testCatalog, openError := openCatalogAt(dataDirectory)
	if openError != nil {
		testState.Fatal(openError)
	}
	testState.Cleanup(func() {
		if closeError := testCatalog.close(); closeError != nil {
			testState.Error(closeError)
		}
	})
	return testCatalog
}

// TestReserveCommitAbortFollowTheAddSteps walks one id through every
// order of the three steps and checks the result of each.
// Author: TASK-4
func TestReserveCommitAbortFollowTheAddSteps(testState *testing.T) {
	openedCatalog := openTestCatalogAt(testState, testState.TempDir())
	stepCases := []struct {
		stepName      string
		runStep       func() error
		expectedError error
	}{
		{"first reserve", func() error { return openedCatalog.reserve(1) }, nil},
		{"reserve while pending", func() error { return openedCatalog.reserve(1) }, ErrVar},
		{"abort", func() error { return openedCatalog.abort(1) }, nil},
		{"abort twice", func() error { return openedCatalog.abort(1) }, errCatalogRecordNotReserved},
		{"reserve after abort", func() error { return openedCatalog.reserve(1) }, nil},
		{"commit", func() error { return openedCatalog.commit(1, []uint32{2, 3}) }, nil},
		{"commit twice", func() error { return openedCatalog.commit(1, []uint32{2, 3}) }, errCatalogRecordNotReserved},
		{"reserve a stored id", func() error { return openedCatalog.reserve(1) }, ErrVar},
		{"commit without reserve", func() error { return openedCatalog.commit(2, []uint32{2}) }, errCatalogRecordNotReserved},
		{"reserve another id", func() error { return openedCatalog.reserve(2) }, nil},
		{"commit with no nodes", func() error { return openedCatalog.commit(2, nil) }, errCatalogRecordReplicaCount},
		{"reserve after a failed commit", func() error { return openedCatalog.reserve(2) }, nil},
	}
	for _, stepCase := range stepCases {
		if stepResult := stepCase.runStep(); !errors.Is(stepResult, stepCase.expectedError) {
			testState.Errorf("%s: got %v, want %v", stepCase.stepName, stepResult, stepCase.expectedError)
		}
	}
	if len(openedCatalog.view.records) != 1 || openedCatalog.view.records[openedCatalog.recordIndexByID[1]].recordID != 1 {
		testState.Fatal("exactly the committed record must be stored and indexed")
	}
}

// TestReserveLetsExactlyOneGoroutineWin starts many goroutines that
// reserve the same id at once; one must get nil and the rest ErrVar. The
// winner commits, and the id must then be stored once. Run with -race, it
// also checks the locking.
// Author: TASK-4
func TestReserveLetsExactlyOneGoroutineWin(testState *testing.T) {
	const goroutineCount = 64
	const contestedRecordID = 77
	openedCatalog := openTestCatalogAt(testState, testState.TempDir())
	var waitGroup sync.WaitGroup
	var winnerCount atomic.Int32
	for range goroutineCount {
		waitGroup.Add(1)
		go func() {
			defer waitGroup.Done()
			reserveError := openedCatalog.reserve(contestedRecordID)
			if reserveError == nil {
				winnerCount.Add(1)
				if commitError := openedCatalog.commit(contestedRecordID, []uint32{1, 2}); commitError != nil {
					testState.Error(commitError)
				}
			} else if !errors.Is(reserveError, ErrVar) {
				testState.Errorf("got %v, want nil or %v", reserveError, ErrVar)
			}
		}()
	}
	waitGroup.Wait()
	if winnerCount.Load() != 1 || len(openedCatalog.view.records) != 1 || len(openedCatalog.pendingRecordIDs) != 0 {
		testState.Fatalf("want 1 winner, 1 record and nothing pending; got %d winners, %d records, %d pending",
			winnerCount.Load(), len(openedCatalog.view.records), len(openedCatalog.pendingRecordIDs))
	}
}

// TestOpenCatalogAtErasesLeftoversAfterTheLastRecord stores two records,
// then writes junk into the next slot and a later one, as a crash in the
// middle of a write can. Opening again must keep the two records and turn
// every byte after them back to zero.
// Author: TASK-4
func TestOpenCatalogAtErasesLeftoversAfterTheLastRecord(testState *testing.T) {
	dataDirectory := testState.TempDir()
	firstCatalog := openTestCatalogAt(testState, dataDirectory)
	for recordID := range uint64(2) {
		if appendError := firstCatalog.appendRecord(recordID, []uint32{1, 2}); appendError != nil {
			testState.Fatal(appendError)
		}
	}
	recordsEnd := int64(catalogHeaderSize + 2*catalogRecordSize)
	for _, junkOffset := range []int64{recordsEnd, recordsEnd + 3*catalogRecordSize + 5} {
		if _, writeError := unix.Pwrite(firstCatalog.fileFD, []byte("junk left by a crash"), junkOffset); writeError != nil {
			testState.Fatal(writeError)
		}
	}
	reopenedCatalog := openTestCatalogAt(testState, dataDirectory)
	if len(reopenedCatalog.view.records) != 2 {
		testState.Fatalf("want 2 records, got %d", len(reopenedCatalog.view.records))
	}
	for byteOffset, fileByte := range reopenedCatalog.mapping[recordsEnd:reopenedCatalog.fileSize] {
		if fileByte != 0 {
			testState.Fatalf("byte %d after the last record is %#x, want 0", byteOffset, fileByte)
		}
	}
	if appendError := reopenedCatalog.appendRecord(2, []uint32{1}); appendError != nil {
		testState.Fatalf("appending after the cleanup: %v", appendError)
	}
}

// TestOpenCatalogAtReportsADamagedHeader checks that a damaged header
// makes openCatalogAt fail and that the file is not rewritten.
// Author: TASK-4
func TestOpenCatalogAtReportsADamagedHeader(testState *testing.T) {
	dataDirectory := testState.TempDir()
	damagedContent := make([]byte, 4096)
	copy(damagedContent, "not a catalog")
	catalogPath := filepath.Join(dataDirectory, catalogFileName)
	if writeError := os.WriteFile(catalogPath, damagedContent, catalogFilePermissions); writeError != nil {
		testState.Fatal(writeError)
	}
	if _, openError := openCatalogAt(dataDirectory); !errors.Is(openError, errCatalogHeaderInvalid) {
		testState.Fatalf("got %v, want %v", openError, errCatalogHeaderInvalid)
	}
	contentAfterOpen, readError := os.ReadFile(catalogPath)
	if readError != nil {
		testState.Fatal(readError)
	}
	if string(contentAfterOpen[:13]) != "not a catalog" {
		testState.Fatal("a damaged header must not be overwritten")
	}
}

// TestLookupAndCountSeeOnlyCommittedRecords checks that lookup returns
// exactly the nodes of a committed record as a private copy, that a
// reserved or unknown id is not found, and that count follows the commits.
// Author: TASK-4
func TestLookupAndCountSeeOnlyCommittedRecords(testState *testing.T) {
	openedCatalog := openTestCatalogAt(testState, testState.TempDir())
	for _, recordID := range []uint64{5, 6} {
		if reserveError := openedCatalog.reserve(recordID); reserveError != nil {
			testState.Fatal(reserveError)
		}
	}
	if commitError := openedCatalog.commit(5, []uint32{0, 8}); commitError != nil {
		testState.Fatal(commitError)
	}
	nodeIDs, found := openedCatalog.lookup(5)
	if !found || !slices.Equal(nodeIDs, []uint32{0, 8}) {
		testState.Fatalf("lookup(5) = %v, %v; want [0 8], true", nodeIDs, found)
	}
	nodeIDs[0] = 99
	if secondNodeIDs, _ := openedCatalog.lookup(5); secondNodeIDs[0] != 0 {
		testState.Fatal("changing the result of lookup must not change the catalog")
	}
	for _, missingRecordID := range []uint64{6, 7} {
		if missingNodeIDs, missingFound := openedCatalog.lookup(missingRecordID); missingFound || missingNodeIDs != nil {
			testState.Errorf("lookup(%d) = %v, %v; want nil, false", missingRecordID, missingNodeIDs, missingFound)
		}
	}
	if recordCount := openedCatalog.count(); recordCount != 1 {
		testState.Fatalf("count is %d, want 1", recordCount)
	}
}

// TestCloseMakesTheCatalogRefuseFurtherUse closes a catalog twice and
// checks every method afterwards, then opens the file again and checks
// that the committed record is still there.
// Author: TASK-4
func TestCloseMakesTheCatalogRefuseFurtherUse(testState *testing.T) {
	dataDirectory := testState.TempDir()
	openedCatalog := openTestCatalogAt(testState, dataDirectory)
	if appendError := openedCatalog.appendRecord(5, []uint32{1, 2}); appendError != nil {
		testState.Fatal(appendError)
	}
	for closeAttempt := range 2 {
		if closeError := openedCatalog.close(); closeError != nil {
			testState.Fatalf("close number %d: %v", closeAttempt+1, closeError)
		}
	}
	if nodeIDs, found := openedCatalog.lookup(5); found || nodeIDs != nil {
		testState.Errorf("lookup after close = %v, %v; want nil, false", nodeIDs, found)
	}
	if recordCount := openedCatalog.count(); recordCount != 0 {
		testState.Errorf("count after close is %d, want 0", recordCount)
	}
	closedCases := map[string]struct {
		stepResult    error
		expectedError error
	}{
		"reserve":      {openedCatalog.reserve(6), errCatalogClosed},
		"appendRecord": {openedCatalog.appendRecord(6, []uint32{1}), errCatalogClosed},
		"commit":       {openedCatalog.commit(6, []uint32{1}), errCatalogRecordNotReserved},
		"abort":        {openedCatalog.abort(6), errCatalogRecordNotReserved},
	}
	for stepName, closedCase := range closedCases {
		if !errors.Is(closedCase.stepResult, closedCase.expectedError) {
			testState.Errorf("%s after close: got %v, want %v", stepName, closedCase.stepResult, closedCase.expectedError)
		}
	}
	reopenedCatalog := openTestCatalogAt(testState, dataDirectory)
	if nodeIDs, found := reopenedCatalog.lookup(5); !found || !slices.Equal(nodeIDs, []uint32{1, 2}) || reopenedCatalog.count() != 1 {
		testState.Fatalf("after reopening: lookup(5) = %v, %v and count %d; want [1 2], true and 1", nodeIDs, found, reopenedCatalog.count())
	}
}

// TestLookupAndCountDuringCommits reads the catalog from several
// goroutines while others commit new records. Run with -race, it checks
// that readers and writers lock correctly; every id must be found at the
// end.
// Author: TASK-4
func TestLookupAndCountDuringCommits(testState *testing.T) {
	const writerCount = 16
	openedCatalog := openTestCatalogAt(testState, testState.TempDir())
	var waitGroup sync.WaitGroup
	for writerIndex := range uint64(writerCount) {
		waitGroup.Add(2)
		go func() {
			defer waitGroup.Done()
			if reserveError := openedCatalog.reserve(writerIndex); reserveError != nil {
				testState.Error(reserveError)
				return
			}
			if commitError := openedCatalog.commit(writerIndex, []uint32{1, 2}); commitError != nil {
				testState.Error(commitError)
			}
		}()
		go func() {
			defer waitGroup.Done()
			for readerRecordID := range uint64(writerCount) {
				if nodeIDs, found := openedCatalog.lookup(readerRecordID); found && len(nodeIDs) != 2 {
					testState.Errorf("lookup(%d) returned %v", readerRecordID, nodeIDs)
				}
				if openedCatalog.count() > writerCount {
					testState.Error("count is larger than the number of commits")
				}
			}
		}()
	}
	waitGroup.Wait()
	for recordID := range uint64(writerCount) {
		if _, found := openedCatalog.lookup(recordID); !found {
			testState.Errorf("id %d was committed but is not found", recordID)
		}
	}
}

// buildCatalogBytes returns the bytes of a valid katalog.log that holds
// recordCount records with ids 0, 1, 2, ..., built in memory without
// touching a file. Every record uses all four node slots and its last byte
// is not zero, so a record that lost any of its final bytes differs from
// the complete one; a file is padded with zeros, which would otherwise
// hide such a cut. The slice is exactly as long as the header and the
// records.
// Author: TASK-4
// Time: O(n) for n records.
// Space: O(n).
// Syscalls: getrandom for the header salt
func buildCatalogBytes(testState testing.TB, recordCount int) (catalogBytes []byte) {
	testState.Helper()
	header, headerError := newCatalogHeader()
	if headerError != nil {
		testState.Fatal(headerError)
	}
	builtBytes := make([]byte, catalogHeaderSize, catalogHeaderSize+recordCount*catalogRecordSize)
	copy(builtBytes, headerAsBytes(header))
	previousChecksum := header.headerCrc32c
	for recordIndex := range recordCount {
		record, recordError := newCatalogRecord(previousChecksum, catalogRecordTypeAdd, catalogMaxNodeCount, uint64(recordIndex), [catalogMaxNodeCount]uint32{1, 2, 3, 0xFFFFFFFF})
		if recordError != nil {
			testState.Fatal(recordError)
		}
		builtBytes = append(builtBytes, recordAsBytes(record)...)
		previousChecksum = record.chainedCrc32c
	}
	return builtBytes
}

// openCatalogWithContent writes fileContent as katalog.log into a fresh
// directory and opens it with openCatalogAt, returning the catalog or the
// error of the open. The catalog is closed when the test ends.
// Author: TASK-4
// Time: O(n) in the length of the content.
// Space: O(n) for the index.
// Syscalls: those of os.WriteFile and openCatalogAt
func openCatalogWithContent(testState *testing.T, fileContent []byte) (openedCatalog *catalog, openError error) {
	testState.Helper()
	dataDirectory := testState.TempDir()
	if writeError := os.WriteFile(filepath.Join(dataDirectory, catalogFileName), fileContent, catalogFilePermissions); writeError != nil {
		testState.Fatal(writeError)
	}
	testCatalog, testOpenError := openCatalogAt(dataDirectory)
	if testOpenError != nil {
		return nil, testOpenError
	}
	testState.Cleanup(func() { _ = testCatalog.close() })
	return testCatalog, nil
}

// TestCatalogSurvivesACutAtEveryByteOffset simulates a crash at every
// point of writing a 4-record catalog: for each length from nothing to the
// whole file, only that prefix is on disk. Opening must keep exactly the
// records that are complete, each must be found, and the catalog must
// accept a new record afterwards.
// Author: TASK-4
func TestCatalogSurvivesACutAtEveryByteOffset(testState *testing.T) {
	const writtenRecordCount = 4
	completeBytes := buildCatalogBytes(testState, writtenRecordCount)
	for cutLength := range len(completeBytes) + 1 {
		expectedCount := uint64(0)
		if cutLength >= catalogHeaderSize {
			expectedCount = uint64((cutLength - catalogHeaderSize) / catalogRecordSize)
		}
		openedCatalog, openError := openCatalogWithContent(testState, completeBytes[:cutLength])
		if openError != nil {
			testState.Fatalf("cut at %d: %v", cutLength, openError)
		}
		if recordCount := openedCatalog.count(); recordCount != expectedCount {
			testState.Fatalf("cut at %d: %d records survive, want %d", cutLength, recordCount, expectedCount)
		}
		for recordID := range expectedCount {
			if _, found := openedCatalog.lookup(recordID); !found {
				testState.Fatalf("cut at %d: record %d is complete but not found", cutLength, recordID)
			}
		}
		if appendError := openedCatalog.appendRecord(1000, []uint32{3}); appendError != nil {
			testState.Fatalf("cut at %d: appending afterwards: %v", cutLength, appendError)
		}
		if closeError := openedCatalog.close(); closeError != nil {
			testState.Fatalf("cut at %d: %v", cutLength, closeError)
		}
	}
}

// TestCatalogDetectsADamagedByteAtEveryOffset inverts one byte at a time
// in a 4-record catalog. Damage in the header must be reported as an
// invalid header; damage in a record must end the log just before it.
// Author: TASK-4
func TestCatalogDetectsADamagedByteAtEveryOffset(testState *testing.T) {
	const writtenRecordCount = 4
	completeBytes := buildCatalogBytes(testState, writtenRecordCount)
	for damagedOffset := range completeBytes {
		damagedBytes := slices.Clone(completeBytes)
		damagedBytes[damagedOffset] ^= 0xFF
		openedCatalog, openError := openCatalogWithContent(testState, damagedBytes)
		if damagedOffset < catalogHeaderSize {
			if !errors.Is(openError, errCatalogHeaderInvalid) {
				testState.Fatalf("damage at %d: got %v, want %v", damagedOffset, openError, errCatalogHeaderInvalid)
			}
			continue
		}
		if openError != nil {
			testState.Fatalf("damage at %d: %v", damagedOffset, openError)
		}
		expectedCount := uint64((damagedOffset - catalogHeaderSize) / catalogRecordSize)
		if recordCount := openedCatalog.count(); recordCount != expectedCount {
			testState.Fatalf("damage at %d: %d records survive, want %d", damagedOffset, recordCount, expectedCount)
		}
		if closeError := openedCatalog.close(); closeError != nil {
			testState.Fatalf("damage at %d: %v", damagedOffset, closeError)
		}
	}
}

// FuzzParseCatalog feeds arbitrary bytes to the scan of katalog.log. It
// must never panic or read outside the input, and the records it accepts
// must fit inside the input and form an unbroken CRC chain.
// Author: TASK-4
func FuzzParseCatalog(fuzzState *testing.F) {
	validBytes := buildCatalogBytes(fuzzState, 3)
	fuzzState.Add(validBytes)
	fuzzState.Add(validBytes[:catalogHeaderSize])
	fuzzState.Add(validBytes[:len(validBytes)-5])
	fuzzState.Add([]byte{})
	fuzzState.Fuzz(func(fuzzTarget *testing.T, fuzzedContent []byte) {
		alignedContent := make([]byte, len(fuzzedContent))
		copy(alignedContent, fuzzedContent)
		view, viewError := newCatalogView(alignedContent, uint64(len(alignedContent)))
		if viewError != nil {
			return
		}
		if catalogHeaderSize+len(view.records)*catalogRecordSize > len(alignedContent) {
			fuzzTarget.Fatalf("%d records do not fit in %d bytes", len(view.records), len(alignedContent))
		}
		previousChecksum := view.header.headerCrc32c
		for recordIndex := range view.records {
			if !validateCatalogRecord(previousChecksum, &view.records[recordIndex]) {
				fuzzTarget.Fatalf("record %d was accepted but does not validate", recordIndex)
			}
			previousChecksum = view.records[recordIndex].chainedCrc32c
		}
	})
}

// benchmarkRecordCount is the catalog size the scan, index and lookup
// benchmarks work on.
const benchmarkRecordCount = 100_000

// BenchmarkAppendRecord measures one durable append: pwrite and fsync.
// Nearly all of the time is the fsync, so the result describes the disk
// under the temporary directory far more than the code.
// Author: TASK-4
func BenchmarkAppendRecord(benchmarkState *testing.B) {
	openedCatalog, openError := openCatalogAt(benchmarkState.TempDir())
	if openError != nil {
		benchmarkState.Fatal(openError)
	}
	benchmarkState.Cleanup(func() { _ = openedCatalog.close() })
	nextRecordID := uint64(0)
	for benchmarkState.Loop() {
		if appendError := openedCatalog.appendRecord(nextRecordID, []uint32{1, 2}); appendError != nil {
			benchmarkState.Fatal(appendError)
		}
		nextRecordID++
	}
}

// BenchmarkParseCatalog measures the scan at startup: validating the
// header and the CRC chain of 100000 records that are already in memory.
// Author: TASK-4
func BenchmarkParseCatalog(benchmarkState *testing.B) {
	catalogBytes := buildCatalogBytes(benchmarkState, benchmarkRecordCount)
	benchmarkState.SetBytes(int64(len(catalogBytes)))
	for benchmarkState.Loop() {
		if _, viewError := newCatalogView(catalogBytes, uint64(len(catalogBytes))); viewError != nil {
			benchmarkState.Fatal(viewError)
		}
	}
}

// BenchmarkNewCatalog measures building the id index for 100000 records,
// the other part of the startup time.
// Author: TASK-4
func BenchmarkNewCatalog(benchmarkState *testing.B) {
	catalogBytes := buildCatalogBytes(benchmarkState, benchmarkRecordCount)
	view, viewError := newCatalogView(catalogBytes, uint64(len(catalogBytes)))
	if viewError != nil {
		benchmarkState.Fatal(viewError)
	}
	for benchmarkState.Loop() {
		if builtCatalog := newCatalog(-1, uint64(len(catalogBytes)), catalogBytes, *view); len(builtCatalog.recordIndexByID) != benchmarkRecordCount {
			benchmarkState.Fatal("the index does not hold every record")
		}
	}
}

// BenchmarkLookup measures finding the nodes of one record among 100000,
// the catalog's share of every GET.
// Author: TASK-4
func BenchmarkLookup(benchmarkState *testing.B) {
	catalogBytes := buildCatalogBytes(benchmarkState, benchmarkRecordCount)
	view, viewError := newCatalogView(catalogBytes, uint64(len(catalogBytes)))
	if viewError != nil {
		benchmarkState.Fatal(viewError)
	}
	builtCatalog := newCatalog(-1, uint64(len(catalogBytes)), catalogBytes, *view)
	nextRecordID := uint64(0)
	for benchmarkState.Loop() {
		if _, found := builtCatalog.lookup(nextRecordID % benchmarkRecordCount); !found {
			benchmarkState.Fatal("a stored record was not found")
		}
		nextRecordID++
	}
}
