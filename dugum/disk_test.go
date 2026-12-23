// File: dugum/disk_test.go
// Author: TASK-1
// Purpose: Tests for the DiskDepo write path: the exact byte layout of both
//   files, save/close/reopen/read, idempotent saves (also concurrent),
//   rejected inputs, ErrClosed after Kapat, crash recovery of damaged
//   files, a fuzz target for the recovery scan, and a Kaydet benchmark
//   (with fsync).
// Imports:
//   - bytes: Equal, Clone and Buffer to compare files and capture the log
//   - encoding/binary: LittleEndian to build the expected layout by hand
//   - errors: Is to check returned error values
//   - fmt: Sprintf for record texts
//   - hash/crc32: ChecksumIEEE for the expected checksum
//   - log: SetOutput and Writer to capture the recovery message
//   - os: ReadFile, WriteFile, OpenFile and Stat on the data files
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
	"fmt"
	"hash/crc32"
	"log"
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

// recordText returns the text the recovery tests store under id.
// Author: TASK-1
// Time: O(1).
// Space: O(1).
// Syscalls: none
func recordText(id uint64) string {
	return fmt.Sprintf("text %d", id)
}

// encodeTestFiles returns the contents of metin.dat with one record per
// entry of textIDs and of vektor.dat with one record per entry of vectorIDs.
// Author: TASK-1
// Time: O(r) for r records.
// Space: O(r).
// Syscalls: none
func encodeTestFiles(textIDs, vectorIDs []uint64) ([]byte, []byte) {
	var textContent, vectorContent []byte
	for _, id := range textIDs {
		textContent = append(textContent, encodeTextRecord(id, recordText(id))...)
	}
	for _, id := range vectorIDs {
		vectorContent = append(vectorContent, encodeVectorRecord(id, testVector(int(id)))...)
	}
	return textContent, vectorContent
}

// writeTestFiles writes both data files into directory.
// Author: TASK-1
// Time: O(s) for s bytes.
// Space: O(1).
// Syscalls: openat, write, close
func writeTestFiles(testRunner testing.TB, directory string, textContent, vectorContent []byte) {
	testRunner.Helper()
	if err := os.WriteFile(filepath.Join(directory, textFileName), textContent, 0o644); err != nil {
		testRunner.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, vectorFileName), vectorContent, 0o644); err != nil {
		testRunner.Fatal(err)
	}
}

// checkTestFiles fails the test unless both data files in directory have
// exactly the wanted contents.
// Author: TASK-1
// Time: O(s) for s bytes.
// Space: O(s).
// Syscalls: openat, read, close
func checkTestFiles(testRunner testing.TB, directory string, wantText, wantVector []byte) {
	testRunner.Helper()
	gotText, err := os.ReadFile(filepath.Join(directory, textFileName))
	if err != nil {
		testRunner.Fatal(err)
	}
	gotVector, err := os.ReadFile(filepath.Join(directory, vectorFileName))
	if err != nil {
		testRunner.Fatal(err)
	}
	if !bytes.Equal(gotText, wantText) || !bytes.Equal(gotVector, wantVector) {
		testRunner.Errorf("files have %d and %d bytes or wrong content, want %d and %d",
			len(gotText), len(gotVector), len(wantText), len(wantVector))
	}
}

// captureLog redirects the standard logger to a buffer until the test ends.
// Author: TASK-1
// Time: O(1).
// Space: O(1).
// Syscalls: none
func captureLog(testRunner testing.TB) *bytes.Buffer {
	testRunner.Helper()
	previousWriter := log.Writer()
	logOutput := &bytes.Buffer{}
	log.SetOutput(logOutput)
	testRunner.Cleanup(func() { log.SetOutput(previousWriter) })
	return logOutput
}

// flipByte returns a copy of content with the byte at position inverted.
// Author: TASK-1
// Time: O(s) for s bytes.
// Space: O(s).
// Syscalls: none
func flipByte(content []byte, position int) []byte {
	damaged := bytes.Clone(content)
	damaged[position] ^= 0xFF
	return damaged
}

// TestRecoveryKeepsValidPrefix opens files holding records 1, 2 and 3 with
// different kinds of damage. The store must open, keep exactly the valid
// prefix of both files, and log only when it cut something. All three
// records are then saved again, like coordinator retries: the cut ones must
// really reach both files, and the next open must find nothing to cut.
// Author: TASK-1
func TestRecoveryKeepsValidPrefix(t *testing.T) {
	allIDs := []uint64{1, 2, 3}
	textContent, vectorContent := encodeTestFiles(allIDs, allIDs)
	textRecordSize := len(textContent) / len(allIDs)
	duplicateText, duplicateVector := encodeTestFiles([]uint64{1, 2, 1}, []uint64{1, 2, 1})
	_, mismatchedVector := encodeTestFiles(nil, []uint64{1, 9, 3})
	_, extraVector := encodeTestFiles(nil, []uint64{1, 2, 3, 4})
	recoveryCases := []struct {
		caseName      string
		textContent   []byte
		vectorContent []byte
		wantCount     int
		wantLog       bool
	}{
		{"undamaged", textContent, vectorContent, 3, false},
		{"empty", nil, nil, 0, false},
		{"torn text", textContent[:len(textContent)-1], vectorContent[:2*vectorRecordSize], 2, true},
		{"partial text header", textContent[:2*textRecordSize+5], vectorContent[:2*vectorRecordSize], 2, true},
		{"text without vector", textContent, vectorContent[:2*vectorRecordSize], 2, true},
		{"torn vector", textContent, vectorContent[:len(vectorContent)-1], 2, true},
		{"vector without text", textContent, extraVector, 3, true},
		{"flipped text byte in the middle", flipByte(textContent, textRecordSize+textHeaderSize), vectorContent, 1, true},
		{"huge text length", flipByte(textContent, textRecordSize+11), vectorContent, 1, true},
		{"different vector id", textContent, mismatchedVector, 1, true},
		{"duplicate id", duplicateText, duplicateVector, 2, true},
		{"vektor.dat lost", textContent, nil, 0, true},
	}
	for _, recoveryCase := range recoveryCases {
		t.Run(recoveryCase.caseName, func(t *testing.T) {
			directory := t.TempDir()
			writeTestFiles(t, directory, recoveryCase.textContent, recoveryCase.vectorContent)
			logOutput := captureLog(t)

			recovered := openTestStore(t, directory)
			if got := recovered.Sayi(); got != recoveryCase.wantCount {
				t.Errorf("Sayi = %d, want %d", got, recoveryCase.wantCount)
			}
			if gotLog := logOutput.Len() > 0; gotLog != recoveryCase.wantLog {
				t.Errorf("recovery log = %q, want a message: %v", logOutput, recoveryCase.wantLog)
			}
			checkTestFiles(t, directory,
				recoveryCase.textContent[:recoveryCase.wantCount*textRecordSize],
				recoveryCase.vectorContent[:recoveryCase.wantCount*vectorRecordSize])
			for _, id := range allIDs {
				if err := recovered.Kaydet(id, recordText(id), testVector(int(id))); err != nil {
					t.Fatalf("Kaydet(%d) after recovery: %v", id, err)
				}
			}
			closeTestStore(t, recovered)
			checkTestFiles(t, directory, textContent, vectorContent)

			logOutput.Reset()
			reopened := openTestStore(t, directory)
			defer closeTestStore(t, reopened)
			if reopened.Sayi() != len(allIDs) || logOutput.Len() > 0 {
				t.Errorf("second open: Sayi = %d, log = %q; want %d and no log", reopened.Sayi(), logOutput, len(allIDs))
			}
		})
	}
}

// TestRecoveryAtEveryTextCut stops the write of a second record after every
// possible number of text bytes; only the first record may survive.
// Author: TASK-1
func TestRecoveryAtEveryTextCut(t *testing.T) {
	captureLog(t)
	textContent, vectorContent := encodeTestFiles([]uint64{1, 2}, []uint64{1})
	firstRecordSize := len(textContent) / 2
	directory := t.TempDir()
	for writtenBytes := firstRecordSize; writtenBytes <= len(textContent); writtenBytes++ {
		writeTestFiles(t, directory, textContent[:writtenBytes], vectorContent)
		store := openTestStore(t, directory)
		if got := store.Sayi(); got != 1 {
			t.Errorf("cut after %d text bytes: Sayi = %d, want 1", writtenBytes, got)
		}
		closeTestStore(t, store)
		checkTestFiles(t, directory, textContent[:firstRecordSize], vectorContent)
	}
}

// TestRecoveryKeepsFilesOnReadError opens metin.dat write-only, so every
// read fails: recovery must return the error and leave both files alone.
// Author: TASK-1
func TestRecoveryKeepsFilesOnReadError(t *testing.T) {
	directory := t.TempDir()
	textContent, vectorContent := encodeTestFiles([]uint64{1, 2}, []uint64{1, 2})
	writeTestFiles(t, directory, textContent, vectorContent)
	textFile, err := os.OpenFile(filepath.Join(directory, textFileName), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	vectorFile, err := openDataFile(directory, vectorFileName)
	if err != nil {
		t.Fatal(err)
	}
	store := &DiskDepo{textFile: textFile, vectorFile: vectorFile, textOffsetByID: map[uint64]int64{}}
	defer closeTestStore(t, store)
	if err := store.recoverRecords(); err == nil || isDamage(err) {
		t.Errorf("recoverRecords = %v, want a read error", err)
	}
	checkTestFiles(t, directory, textContent, vectorContent)
}

// FuzzIndexMatchingRecords feeds damaged files to the recovery scan:
// arbitrary bytes as metin.dat, and a vektor.dat with one record per byte
// of vectorIDs (at most 16) whose last cutBytes bytes are missing. Vectors
// are built from ids because raw 1544-byte records make the fuzzer spend
// its time on minimizing inputs. The scan must never panic or allocate
// without bound, may stop only on damage, and must keep a valid prefix:
// every indexed record reads back, vektor.dat has one record per text, and
// scanning the kept prefix again finds the same records and no damage.
// Author: TASK-1
func FuzzIndexMatchingRecords(f *testing.F) {
	textContent, _ := encodeTestFiles([]uint64{1, 2}, nil)
	duplicateText, _ := encodeTestFiles([]uint64{1, 1}, nil)
	f.Add([]byte{}, []byte{}, uint16(0))
	f.Add(textContent, []byte{1, 2}, uint16(0))
	f.Add(textContent, []byte{1, 2}, uint16(1))
	f.Add(textContent, []byte{1, 2, 3}, uint16(0))
	f.Add(textContent[:len(textContent)-1], []byte{1, 2}, uint16(0))
	f.Add(duplicateText, []byte{1, 1}, uint16(0))
	f.Add([]byte{1, 0, 0, 0, 0, 0, 0, 0, 0xFF, 0xFF, 0xFF, 0xFF, 0, 0, 0, 0}, []byte{1}, uint16(0))
	f.Fuzz(func(t *testing.T, fuzzedText, vectorIDs []byte, cutBytes uint16) {
		var fuzzedVector []byte
		for _, vectorID := range vectorIDs[:min(len(vectorIDs), 16)] {
			fuzzedVector = append(fuzzedVector, encodeVectorRecord(uint64(vectorID), make([]byte, vektor.Bayt))...)
		}
		fuzzedVector = fuzzedVector[:max(0, len(fuzzedVector)-int(cutBytes))]
		directory := t.TempDir()
		writeTestFiles(t, directory, fuzzedText, fuzzedVector)
		textFile, err := openDataFile(directory, textFileName)
		if err != nil {
			t.Fatal(err)
		}
		vectorFile, err := openDataFile(directory, vectorFileName)
		if err != nil {
			t.Fatal(err)
		}
		store := &DiskDepo{textFile: textFile, vectorFile: vectorFile, textOffsetByID: map[uint64]int64{}}
		defer closeTestStore(t, store)
		scanErr := store.indexMatchingRecords(int64(len(fuzzedText)), int64(len(fuzzedVector)))
		if scanErr != nil && !isDamage(scanErr) {
			t.Fatalf("unexpected scan error: %v", scanErr)
		}
		keptEverything := store.textFileSize == int64(len(fuzzedText)) && store.vectorFileSize == int64(len(fuzzedVector))
		if keptEverything != (scanErr == nil) {
			t.Fatalf("kept %d and %d bytes of %d and %d with scan error %v",
				store.textFileSize, store.vectorFileSize, len(fuzzedText), len(fuzzedVector), scanErr)
		}
		if store.publishedCount != len(store.textOffsetByID) || store.vectorFileSize != int64(store.publishedCount)*vectorRecordSize {
			t.Fatalf("published %d records, indexed %d, kept %d vector bytes",
				store.publishedCount, len(store.textOffsetByID), store.vectorFileSize)
		}
		for id, textOffset := range store.textOffsetByID {
			if _, err := store.readTextUnlocked(textOffset); err != nil {
				t.Fatalf("indexed id %d does not read back: %v", id, err)
			}
		}
		rescanned := &DiskDepo{textFile: textFile, vectorFile: vectorFile, textOffsetByID: map[uint64]int64{}}
		if err := rescanned.indexMatchingRecords(store.textFileSize, store.vectorFileSize); err != nil || rescanned.publishedCount != store.publishedCount {
			t.Fatalf("second scan of the kept prefix: %d records, %v; want %d, nil", rescanned.publishedCount, err, store.publishedCount)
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
