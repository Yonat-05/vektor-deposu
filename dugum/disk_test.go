// File: dugum/disk_test.go
// Author: TASK-1, TASK-2
// Purpose: Tests for DiskDepo: the exact byte layout of both files,
//   save/close/reopen/read, idempotent saves (also concurrent), rejected
//   inputs, ErrClosed after Kapat, the directory lock, crash recovery of
//   damaged files, a fuzz target for the recovery scan, mmap search via Ara (ranking, remapping
//   on growth, edge cases, concurrent Kaydet/Ara/Kapat), and Kaydet/Ara
//   benchmarks (with fsync for Kaydet).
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
//   - vektordeposu/vektor: Boyut, Kodla, ErrBoyut and Sonuc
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

// TestSecondOpenKeepsUnfinishedRecord writes a text record without its
// vector, as a running Kaydet does between its two writes, and opens the
// directory again: the second open must fail and leave both files alone.
// After Kapat the directory opens again and recovery cuts that record.
// Author: TASK-1
func TestSecondOpenKeepsUnfinishedRecord(t *testing.T) {
	directory := t.TempDir()
	store := openTestStore(t, directory)
	if err := store.Kaydet(1, recordText(1), testVector(1)); err != nil {
		t.Fatalf("Kaydet: %v", err)
	}
	textSize := dataFileSize(t, directory, textFileName)
	if err := appendAndSync(store.textFile, encodeTextRecord(2, recordText(2))); err != nil {
		t.Fatalf("appendAndSync: %v", err)
	}
	unfinishedSize := dataFileSize(t, directory, textFileName)
	second, err := AcDiskDepo(directory)
	if !errors.Is(err, errDirectoryInUse) {
		if err == nil {
			closeTestStore(t, second)
		}
		t.Errorf("second AcDiskDepo error = %v, want errDirectoryInUse", err)
	}
	if got := dataFileSize(t, directory, textFileName); got != unfinishedSize {
		t.Errorf("%s has %d bytes after the second open, want %d", textFileName, got, unfinishedSize)
	}
	closeTestStore(t, store)
	closeTestStore(t, openTestStore(t, directory))
	if got := dataFileSize(t, directory, textFileName); got != textSize {
		t.Errorf("%s has %d bytes after recovery, want %d", textFileName, got, textSize)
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

// basisVector returns a vektor.Boyut-length vector with weight at axis and
// zero in all other positions, so dot products are exact without rounding.
// Author: TASK-2
// Time: O(d) for d = vektor.Boyut.
// Space: O(d).
// Syscalls: none
func basisVector(axis int, weight float32) []float32 {
	values := make([]float32, vektor.Boyut)
	values[axis] = weight
	return values
}

// TestSearchRankingAndText checks that Ara ranks by dot product, breaks
// ties by smaller id, loads matching texts, and works after reopening.
// Author: TASK-2
func TestSearchRankingAndText(t *testing.T) {
	directory := t.TempDir()
	store := openTestStore(t, directory)
	if err := store.Kaydet(10, "low", vektor.Kodla(basisVector(0, 0.25))); err != nil {
		t.Fatalf("Kaydet(10): %v", err)
	}
	if err := store.Kaydet(30, "tie-high-id", vektor.Kodla(basisVector(0, 0.5))); err != nil {
		t.Fatalf("Kaydet(30): %v", err)
	}
	if err := store.Kaydet(20, "tie-low-id", vektor.Kodla(basisVector(0, 0.5))); err != nil {
		t.Fatalf("Kaydet(20): %v", err)
	}
	if err := store.Kaydet(40, "best", vektor.Kodla(basisVector(0, 1.0))); err != nil {
		t.Fatalf("Kaydet(40): %v", err)
	}
	if err := store.Kaydet(50, "orthogonal", vektor.Kodla(basisVector(1, 1.0))); err != nil {
		t.Fatalf("Kaydet(50): %v", err)
	}

	wantResults := []vektor.Sonuc{
		{ID: 40, Skor: 1.0, Metin: "best"},
		{ID: 20, Skor: 0.5, Metin: "tie-low-id"},
		{ID: 30, Skor: 0.5, Metin: "tie-high-id"},
	}
	query := basisVector(0, 1.0)
	results, err := store.Ara(query, 3)
	if err != nil {
		t.Fatalf("Ara: %v", err)
	}
	if len(results) != len(wantResults) {
		t.Fatalf("Ara returned %d results, want %d", len(results), len(wantResults))
	}
	for index := range wantResults {
		if results[index] != wantResults[index] {
			t.Errorf("result[%d] = %+v, want %+v", index, results[index], wantResults[index])
		}
	}
	closeTestStore(t, store)

	reopened := openTestStore(t, directory)
	defer closeTestStore(t, reopened)
	reopenedResults, err := reopened.Ara(query, 3)
	if err != nil {
		t.Fatalf("Ara after reopen: %v", err)
	}
	if len(reopenedResults) != len(wantResults) {
		t.Fatalf("Ara after reopen returned %d results, want %d", len(reopenedResults), len(wantResults))
	}
	for index := range wantResults {
		if reopenedResults[index] != wantResults[index] {
			t.Errorf("reopened result[%d] = %+v, want %+v", index, reopenedResults[index], wantResults[index])
		}
	}
}

// TestSearchGrowthRemaps checks that Ara lazily grows its mmap when new
// records are saved after an earlier search.
// Author: TASK-2
func TestSearchGrowthRemaps(t *testing.T) {
	store := openTestStore(t, t.TempDir())
	defer closeTestStore(t, store)
	query := basisVector(0, 1.0)

	if err := store.Kaydet(1, "first", vektor.Kodla(basisVector(0, 0.25))); err != nil {
		t.Fatalf("Kaydet(1): %v", err)
	}
	if err := store.Kaydet(2, "second", vektor.Kodla(basisVector(0, 0.5))); err != nil {
		t.Fatalf("Kaydet(2): %v", err)
	}
	firstResults, err := store.Ara(query, 2)
	if err != nil {
		t.Fatalf("first Ara: %v", err)
	}
	if len(firstResults) != 2 || firstResults[0].ID != 2 {
		t.Fatalf("first Ara = %+v, want id 2 first", firstResults)
	}
	if len(store.vectorMapping) != 2*vectorRecordSize {
		t.Fatalf("initial mapping = %d bytes, want %d", len(store.vectorMapping), 2*vectorRecordSize)
	}

	if err := store.Kaydet(3, "newest", vektor.Kodla(basisVector(0, 1.0))); err != nil {
		t.Fatalf("Kaydet(3): %v", err)
	}
	if err := store.Kaydet(4, "fourth", vektor.Kodla(basisVector(0, 0.75))); err != nil {
		t.Fatalf("Kaydet(4): %v", err)
	}
	secondResults, err := store.Ara(query, 2)
	if err != nil {
		t.Fatalf("second Ara: %v", err)
	}
	if len(secondResults) != 2 || secondResults[0].ID != 3 || secondResults[1].ID != 4 {
		t.Fatalf("second Ara = %+v, want ids 3 then 4", secondResults)
	}
	if len(store.vectorMapping) != 4*vectorRecordSize {
		t.Fatalf("grown mapping = %d bytes, want %d", len(store.vectorMapping), 4*vectorRecordSize)
	}
}

// TestSearchEdgeCasesAndErrors checks empty stores, non-positive limits,
// wrong query length, missing text entries, unmapping on Kapat, and
// ErrClosed after Kapat.
// Author: TASK-2
func TestSearchEdgeCasesAndErrors(t *testing.T) {
	store := openTestStore(t, t.TempDir())
	query := basisVector(0, 1.0)

	results, err := store.Ara(query, 5)
	if err != nil || len(results) != 0 {
		t.Errorf("Ara on empty store = %+v, %v; want empty, nil", results, err)
	}
	if results, err = store.Ara(query, 0); err != nil || len(results) != 0 {
		t.Errorf("Ara(limit=0) = %+v, %v; want empty, nil", results, err)
	}
	if results, err = store.Ara(query, -2); err != nil || len(results) != 0 {
		t.Errorf("Ara(limit=-2) = %+v, %v; want empty, nil", results, err)
	}
	if _, err = store.Ara(make([]float32, 10), 5); !errors.Is(err, vektor.ErrBoyut) {
		t.Errorf("Ara with wrong query length = %v, want vektor.ErrBoyut", err)
	}

	if err = store.Kaydet(1, "only", vektor.Kodla(query)); err != nil {
		t.Fatalf("Kaydet(1): %v", err)
	}
	delete(store.textOffsetByID, 1)
	if _, err = store.Ara(query, 5); !errors.Is(err, errFilesDisagree) {
		t.Errorf("Ara with missing text entry = %v, want errFilesDisagree", err)
	}

	if store.vectorMapping == nil {
		t.Fatal("vectorMapping is nil before Kapat")
	}
	closeTestStore(t, store)
	if store.vectorMapping != nil {
		t.Error("vectorMapping is still set after Kapat")
	}
	if _, err = store.Ara(query, 5); !errors.Is(err, ErrClosed) {
		t.Errorf("Ara after Kapat = %v, want ErrClosed", err)
	}
}

// TestConcurrentSearchSaveAndClose runs Kaydet and Ara concurrently under
// the race detector, then closes the store while calls are still active.
// Author: TASK-2
func TestConcurrentSearchSaveAndClose(t *testing.T) {
	store := openTestStore(t, t.TempDir())
	defer closeTestStore(t, store)
	query := basisVector(0, 1.0)

	var searchGroup sync.WaitGroup
	for writerNumber := range 2 {
		searchGroup.Go(func() {
			for recordNumber := range 15 {
				id := uint64(writerNumber*100 + recordNumber + 1)
				if err := store.Kaydet(id, "concurrent search", vektor.Kodla(query)); err != nil {
					t.Errorf("Kaydet(%d): %v", id, err)
				}
			}
		})
	}
	for range 4 {
		searchGroup.Go(func() {
			for range 40 {
				results, err := store.Ara(query, 5)
				if err != nil {
					t.Errorf("Ara: %v", err)
					return
				}
				for _, result := range results {
					if result.Metin != "concurrent search" {
						t.Errorf("Ara returned text %q, want %q", result.Metin, "concurrent search")
					}
				}
			}
		})
	}
	searchGroup.Wait()

	var closeGroup sync.WaitGroup
	for range 4 {
		closeGroup.Go(func() {
			for range 30 {
				if _, err := store.Ara(query, 5); err != nil && !errors.Is(err, ErrClosed) {
					t.Errorf("Ara during close: %v", err)
				}
			}
		})
	}
	closeGroup.Go(func() {
		for recordNumber := range 15 {
			id := uint64(1000 + recordNumber)
			if err := store.Kaydet(id, "closing", vektor.Kodla(query)); err != nil && !errors.Is(err, ErrClosed) {
				t.Errorf("Kaydet during close: %v", err)
			}
		}
	})
	closeGroup.Go(func() {
		if err := store.Kapat(); err != nil {
			t.Errorf("Kapat: %v", err)
		}
	})
	closeGroup.Wait()
}

// TestBytesAsFloat32Slice verifies that little-endian encoded float32 bytes
// decode back to the exact original values without copying.
// Author: TASK-2
func TestBytesAsFloat32Slice(t *testing.T) {
	wantValues := basisVector(7, 0.75)
	wantValues[0] = -1.5
	wantValues[vektor.Boyut-1] = 2.25
	encoded := vektor.Kodla(wantValues)
	gotValues := bytesAsFloat32Slice(encoded)
	if len(gotValues) != len(wantValues) {
		t.Fatalf("len(gotValues) = %d, want %d", len(gotValues), len(wantValues))
	}
	for index := range wantValues {
		if gotValues[index] != wantValues[index] {
			t.Errorf("gotValues[%d] = %v, want %v", index, gotValues[index], wantValues[index])
		}
	}
}

// BenchmarkAra measures a warm mmap search over 1,000 records.
// Author: TASK-2
func BenchmarkAra(b *testing.B) {
	directory := b.TempDir()
	var textData []byte
	var vectorData []byte
	for recordNumber := range 1000 {
		id := uint64(recordNumber + 1)
		textData = append(textData, encodeTextRecord(id, "a sentence of a typical tale")...)
		vectorData = append(vectorData, encodeVectorRecord(id, testVector(recordNumber+1))...)
	}
	if err := os.WriteFile(filepath.Join(directory, textFileName), textData, 0o644); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, vectorFileName), vectorData, 0o644); err != nil {
		b.Fatal(err)
	}
	store := openTestStore(b, directory)
	defer closeTestStore(b, store)
	query := basisVector(0, 1.0)
	if _, err := store.Ara(query, 10); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if _, err := store.Ara(query, 10); err != nil {
			b.Fatal(err)
		}
	}
}
