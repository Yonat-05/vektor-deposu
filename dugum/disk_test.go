// File: dugum/disk_test.go
// Author: TASK-1
// Purpose: Tests for the DiskDepo write path: the exact byte layout of both
//   files, save/close/reopen/read, idempotent saves (also concurrent),
//   rejected inputs, ErrClosed after Kapat, damaged files on open, a fuzz
//   target for the metin.dat scan, and a Kaydet benchmark (with fsync).
// Imports:
//   - bytes: Equal to compare file contents
//   - encoding/binary: LittleEndian to build the expected layout by hand
//   - errors: Is to check returned error values
//   - hash/crc32: ChecksumIEEE for the expected checksum
//   - os: ReadFile, WriteFile, Stat, Truncate on the data files
//   - path/filepath: Join for the data file paths
//   - sync: WaitGroup for the concurrency tests
//   - testing: T, B, F and TB
//   - vektordeposu/vektor: Boyut, Kodla and ErrBoyut
// Exports:
//   - none

package dugum

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"vektordeposu/vektor"
)

// testVector returns a valid vektor.Bayt-byte vector whose values depend
// on seed, so different records get different vectors.
// Author: TASK-1
// Time: O(d) for d = vektor.Boyut.
// Space: O(d).
// Syscalls: none
func testVector(seed int) []byte {
	values := make([]float32, vektor.Boyut)
	for index := range values {
		values[index] = float32(seed) + float32(index)/1000
	}
	return vektor.Kodla(values)
}

// openTestStore opens a DiskDepo in directory and fails the test on error.
// Author: TASK-1
// Time: O(s) for s bytes already in metin.dat.
// Space: O(r) for r records.
// Syscalls: openat, fstat, pread64, fsync, close
func openTestStore(testRunner testing.TB, directory string) *DiskDepo {
	testRunner.Helper()
	store, err := AcDiskDepo(directory)
	if err != nil {
		testRunner.Fatalf("AcDiskDepo(%s): %v", directory, err)
	}
	return store
}

// closeTestStore closes store and fails the test on error.
// Author: TASK-1
// Time: O(1).
// Space: O(1).
// Syscalls: close
func closeTestStore(testRunner testing.TB, store *DiskDepo) {
	testRunner.Helper()
	if err := store.Kapat(); err != nil {
		testRunner.Fatalf("Kapat: %v", err)
	}
}

// dataFileSize returns the size of fileName in directory.
// Author: TASK-1
// Time: O(1).
// Space: O(1).
// Syscalls: newfstatat
func dataFileSize(testRunner testing.TB, directory, fileName string) int64 {
	testRunner.Helper()
	fileInfo, err := os.Stat(filepath.Join(directory, fileName))
	if err != nil {
		testRunner.Fatalf("stat %s: %v", fileName, err)
	}
	return fileInfo.Size()
}

// saveTestRecords stores records in a new store in directory and closes it.
// Author: TASK-1
// Time: O(r) records, each with two fsyncs.
// Space: O(1).
// Syscalls: openat, write, fsync, close
func saveTestRecords(testRunner testing.TB, directory string, records map[uint64]string) {
	testRunner.Helper()
	store := openTestStore(testRunner, directory)
	for id, text := range records {
		if err := store.Kaydet(id, text, testVector(int(id))); err != nil {
			testRunner.Fatalf("Kaydet(%d): %v", id, err)
		}
	}
	closeTestStore(testRunner, store)
}

// TestRecordLayoutOnDisk checks the exact bytes of both files against the
// format in the assignment (section 5.1), built by hand.
// Author: TASK-1
func TestRecordLayoutOnDisk(t *testing.T) {
	directory := t.TempDir()
	const recordID = uint64(0x0102030405060708)
	vector := testVector(3)
	store := openTestStore(t, directory)
	if err := store.Kaydet(recordID, "Ali", vector); err != nil {
		t.Fatalf("Kaydet: %v", err)
	}
	closeTestStore(t, store)

	wantText := binary.LittleEndian.AppendUint64(nil, recordID)
	wantText = binary.LittleEndian.AppendUint32(wantText, 3)
	wantText = binary.LittleEndian.AppendUint32(wantText, crc32.ChecksumIEEE([]byte("Ali")))
	wantText = append(wantText, "Ali"...)
	wantVector := append(binary.LittleEndian.AppendUint64(nil, recordID), vector...)

	gotText, err := os.ReadFile(filepath.Join(directory, textFileName))
	if err != nil {
		t.Fatal(err)
	}
	gotVector, err := os.ReadFile(filepath.Join(directory, vectorFileName))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotText, wantText) {
		t.Errorf("metin.dat = % x, want % x", gotText, wantText)
	}
	if len(gotVector) != 1544 || !bytes.Equal(gotVector, wantVector) {
		t.Errorf("vektor.dat has %d bytes or wrong content, want the 1544-byte record", len(gotVector))
	}
}

// TestSaveCloseReopenGet stores records, reopens the store and reads them
// back, including an empty text.
// Author: TASK-1
func TestSaveCloseReopenGet(t *testing.T) {
	directory := t.TempDir()
	records := map[uint64]string{1: "first sentence", 2: "", 42: "the answer"}
	saveTestRecords(t, directory, records)

	reopened := openTestStore(t, directory)
	defer closeTestStore(t, reopened)
	if got := reopened.Sayi(); got != len(records) {
		t.Errorf("Sayi = %d, want %d", got, len(records))
	}
	for id, wantText := range records {
		gotText, found, err := reopened.Getir(id)
		if err != nil || !found || gotText != wantText {
			t.Errorf("Getir(%d) = %q, %v, %v; want %q, true, nil", id, gotText, found, err, wantText)
		}
	}
}

// TestGetMissingID returns found=false without an error.
// Author: TASK-1
func TestGetMissingID(t *testing.T) {
	store := openTestStore(t, t.TempDir())
	defer closeTestStore(t, store)
	if gotText, found, err := store.Getir(99); err != nil || found || gotText != "" {
		t.Errorf("Getir(99) = %q, %v, %v; want \"\", false, nil", gotText, found, err)
	}
}

// TestSaveSameIDTwiceWritesOnce checks that a repeated id returns nil, does
// not grow either file, and keeps the first text.
// Author: TASK-1
func TestSaveSameIDTwiceWritesOnce(t *testing.T) {
	directory := t.TempDir()
	store := openTestStore(t, directory)
	defer closeTestStore(t, store)
	if err := store.Kaydet(7, "original", testVector(7)); err != nil {
		t.Fatalf("first Kaydet: %v", err)
	}
	textSizeBefore := dataFileSize(t, directory, textFileName)
	vectorSizeBefore := dataFileSize(t, directory, vectorFileName)
	if err := store.Kaydet(7, "retry", testVector(7)); err != nil {
		t.Fatalf("second Kaydet: %v", err)
	}
	if dataFileSize(t, directory, textFileName) != textSizeBefore || dataFileSize(t, directory, vectorFileName) != vectorSizeBefore {
		t.Error("a repeated id grew the data files")
	}
	if gotText, _, _ := store.Getir(7); gotText != "original" || store.Sayi() != 1 {
		t.Errorf("after retry: Getir = %q, Sayi = %d; want \"original\", 1", gotText, store.Sayi())
	}
}

// TestConcurrentSavesOfSameIDWriteOnce runs many Kaydet calls for one id at
// once; exactly one record must reach the files.
// Author: TASK-1
func TestConcurrentSavesOfSameIDWriteOnce(t *testing.T) {
	directory := t.TempDir()
	store := openTestStore(t, directory)
	defer closeTestStore(t, store)
	var waitGroup sync.WaitGroup
	saveErrors := make(chan error, 16)
	for range 16 {
		waitGroup.Go(func() {
			saveErrors <- store.Kaydet(5, "same", testVector(5))
		})
	}
	waitGroup.Wait()
	close(saveErrors)
	for err := range saveErrors {
		if err != nil {
			t.Fatalf("Kaydet: %v", err)
		}
	}
	if got := dataFileSize(t, directory, vectorFileName); got != vectorRecordSize {
		t.Errorf("vektor.dat has %d bytes, want one record (%d)", got, vectorRecordSize)
	}
}

// TestConcurrentSavesAndReads runs writers and readers together; with
// -race it checks the locking rules, and every saved id must be readable.
// Author: TASK-1
func TestConcurrentSavesAndReads(t *testing.T) {
	store := openTestStore(t, t.TempDir())
	defer closeTestStore(t, store)
	var waitGroup sync.WaitGroup
	for writerNumber := range 4 {
		waitGroup.Go(func() {
			for recordNumber := range 25 {
				id := uint64(writerNumber*100 + recordNumber)
				if err := store.Kaydet(id, "concurrent", testVector(int(id))); err != nil {
					t.Errorf("Kaydet(%d): %v", id, err)
				}
			}
		})
	}
	for range 4 {
		waitGroup.Go(func() {
			for lookupNumber := range 200 {
				if _, _, err := store.Getir(uint64(lookupNumber)); err != nil {
					t.Errorf("Getir: %v", err)
				}
				store.Sayi()
			}
		})
	}
	waitGroup.Wait()
	if got := store.Sayi(); got != 100 {
		t.Errorf("Sayi = %d, want 100", got)
	}
}

// TestSaveRejectsWrongVectorSize returns vektor.ErrBoyut and writes nothing.
// Author: TASK-1
func TestSaveRejectsWrongVectorSize(t *testing.T) {
	directory := t.TempDir()
	store := openTestStore(t, directory)
	defer closeTestStore(t, store)
	if err := store.Kaydet(1, "short vector", make([]byte, 100)); !errors.Is(err, vektor.ErrBoyut) {
		t.Errorf("Kaydet error = %v, want vektor.ErrBoyut", err)
	}
	if dataFileSize(t, directory, textFileName) != 0 || store.Sayi() != 0 {
		t.Error("a rejected record was written")
	}
}

// TestMethodsAfterCloseReturnErrClosed checks Kaydet and Getir after Kapat,
// and that a second Kapat is harmless.
// Author: TASK-1
func TestMethodsAfterCloseReturnErrClosed(t *testing.T) {
	store := openTestStore(t, t.TempDir())
	closeTestStore(t, store)
	if err := store.Kaydet(1, "late", testVector(1)); !errors.Is(err, ErrClosed) {
		t.Errorf("Kaydet after Kapat = %v, want ErrClosed", err)
	}
	if _, _, err := store.Getir(1); !errors.Is(err, ErrClosed) {
		t.Errorf("Getir after Kapat = %v, want ErrClosed", err)
	}
	if err := store.Kapat(); err != nil {
		t.Errorf("second Kapat = %v, want nil", err)
	}
}

// TestOpenRejectsDamagedFiles checks that, until crash recovery exists, a
// damaged file makes AcDiskDepo fail with the matching error instead of
// serving wrong data.
// Author: TASK-1
func TestOpenRejectsDamagedFiles(t *testing.T) {
	damageCases := []struct {
		caseName  string
		fileName  string
		damage    func(fileContent []byte) []byte
		wantError error
	}{
		{"torn text tail", textFileName, func(fileContent []byte) []byte { return fileContent[:len(fileContent)-1] }, errTornRecord},
		{"partial text header", textFileName, func(fileContent []byte) []byte { return append(fileContent, 1, 2, 3) }, errTornRecord},
		{"flipped text byte", textFileName, func(fileContent []byte) []byte {
			fileContent[len(fileContent)-1] ^= 0xFF
			return fileContent
		}, errChecksumMismatch},
		{"torn vector tail", vectorFileName, func(fileContent []byte) []byte { return fileContent[:len(fileContent)-1] }, errFilesDisagree},
	}
	for _, damageCase := range damageCases {
		t.Run(damageCase.caseName, func(t *testing.T) {
			directory := t.TempDir()
			saveTestRecords(t, directory, map[uint64]string{1: "one", 2: "two"})
			filePath := filepath.Join(directory, damageCase.fileName)
			fileContent, err := os.ReadFile(filePath)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filePath, damageCase.damage(fileContent), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := AcDiskDepo(directory); !errors.Is(err, damageCase.wantError) {
				t.Errorf("AcDiskDepo error = %v, want %v", err, damageCase.wantError)
			}
		})
	}
}

// FuzzIndexTextFile feeds arbitrary bytes as metin.dat to the index scan.
// It must never panic or allocate without bound; on success every indexed
// record must read back with a valid checksum, and on failure the error
// must be one of the scan's own errors.
// Author: TASK-1
func FuzzIndexTextFile(f *testing.F) {
	f.Add([]byte{})
	f.Add(encodeTextRecord(1, "one"))
	f.Add(append(encodeTextRecord(1, "one"), encodeTextRecord(2, "two")...))
	f.Add(append(encodeTextRecord(1, "one"), encodeTextRecord(1, "one")...))
	f.Add([]byte{1, 0, 0, 0, 0, 0, 0, 0, 0xFF, 0xFF, 0xFF, 0xFF, 0, 0, 0, 0})
	f.Fuzz(func(t *testing.T, fileContent []byte) {
		filePath := filepath.Join(t.TempDir(), textFileName)
		if err := os.WriteFile(filePath, fileContent, 0o644); err != nil {
			t.Fatal(err)
		}
		textFile, err := os.Open(filePath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if closeErr := textFile.Close(); closeErr != nil {
				t.Error(closeErr)
			}
		})
		store := &DiskDepo{textFile: textFile, textOffsetByID: map[uint64]int64{}}
		recordCount, err := store.indexTextFile(int64(len(fileContent)))
		if err != nil {
			if !errors.Is(err, errTornRecord) && !errors.Is(err, errChecksumMismatch) && !errors.Is(err, errDuplicateID) {
				t.Fatalf("unexpected scan error: %v", err)
			}
			return
		}
		if recordCount != len(store.textOffsetByID) {
			t.Fatalf("scan counted %d records but indexed %d", recordCount, len(store.textOffsetByID))
		}
		for id, textOffset := range store.textOffsetByID {
			if _, err := store.readTextUnlocked(textOffset); err != nil {
				t.Fatalf("indexed id %d does not read back: %v", id, err)
			}
		}
	})
}

// BenchmarkKaydet measures Kaydet with both fsyncs (the base of M2).
// Author: TASK-1
func BenchmarkKaydet(b *testing.B) {
	store := openTestStore(b, b.TempDir())
	defer closeTestStore(b, store)
	vector := testVector(1)
	nextID := uint64(0)
	for b.Loop() {
		nextID++
		if err := store.Kaydet(nextID, "a sentence of a typical tale", vector); err != nil {
			b.Fatal(err)
		}
	}
}
