// File: koordinator/yerlesim.go
// Author: TASK-3
// Purpose: The placement layer: it decides which nodes store each record and
//   collects the records back from them. This file holds the Yerlesim
//   interface, which is all the client server (sunucu.go) uses, the errors
//   its functions return, and ShardYerlesim, which keeps R copies of every
//   record. kume.conf picks the implementation: YERLESIM=basit is
//   BasitYerlesim (basit_yerlesim.go), YERLESIM=shard is ShardYerlesim.
//   The Yerlesim interface and the error values come from the course
//   template; TASK-3 rewrote only their comments.
// Imports:
//   - context: Context for the time limits of a request
//   - encoding/binary: LittleEndian to turn an id into the bytes to hash
//   - errors: New for the error values
//   - fmt: Errorf for the errors of YeniShardYerlesim
//   - hash/fnv: New64a, the hash that maps an id to a shard
//   - vektordeposu/vektor: Sonuc, one search result
// Exports:
//   - Yerlesim
//   - ErrVar
//   - ErrYetersizKopya
//   - ErrBulunamadi
//   - ErrErisilemez
//   - ErrYapilmadi
//   - ShardYerlesim
//   - YeniShardYerlesim
//   - ShardYerlesim.Ekle
//   - ShardYerlesim.Getir
//   - ShardYerlesim.Sor
//   - ShardYerlesim.Toplam

package koordinator

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/fnv"

	"vektordeposu/vektor"
)

// Yerlesim decides which nodes store each record and reads the records back
// from those nodes. It comes from the course template; TASK-3 rewrote only
// its comments.
// Author: TASK-3
type Yerlesim interface {
	// Ekle writes the record to R nodes. nil means that R nodes and the
	// catalog have all stored it with fsync, so the client may get OK.
	// Errors: ErrVar, ErrYetersizKopya.
	Ekle(ctx context.Context, id uint64, metin string, v []byte) error

	// Getir reads the text of the record from the nodes that hold a copy.
	// Errors: ErrBulunamadi, ErrErisilemez.
	Getir(ctx context.Context, id uint64) (string, error)

	// Sor finds the k records closest to the question vector v. The client
	// sees cevapVeren (nodes that answered) and sorgulanan (nodes asked) as
	// "RESULTS n 4/5".
	Sor(ctx context.Context, v []byte, k int) (sonuclar []vektor.Sonuc, cevapVeren, sorgulanan int, err error)

	// Toplam returns the number of records in the catalog, shown on the
	// TOPLAM line of STATS.
	Toplam() int
}

// Errors of the placement layer, from the course template. sunucu.go turns
// them into client replies.
var (
	// ErrVar means the id is already stored or is being added right now.
	ErrVar = errors.New("VAR")
	// ErrYetersizKopya means fewer than R nodes confirmed the write.
	ErrYetersizKopya = errors.New("YETERSIZ_KOPYA")
	// ErrBulunamadi means the id is not in the catalog.
	ErrBulunamadi = errors.New("NOT_FOUND")
	// ErrErisilemez means no node holding a copy could be read.
	ErrErisilemez = errors.New("ERISILEMEZ")
	// ErrYapilmadi means the function is not written yet.
	ErrYapilmadi = errors.New("henuz yazilmadi")
)

// Fixed values of the shard map.
const (
	// shardCount is the number of shards. It must stay 256, because shardOf
	// uses one byte of the hash as the shard number.
	shardCount = 256
	// shardHashShift moves the top byte of a 64-bit hash to the bottom.
	shardHashShift = 56
	// maxReplicaCount is the largest R: a catalog record has room for this
	// many node ids.
	maxReplicaCount = catalogMaxNodeCount
)

// ShardYerlesim splits the records into shards and stores every shard on R
// different nodes. The shard map (which shard is on which nodes) is not
// stored: shardOf and nodesOfShard calculate it from the id and the node
// list, which Kume keeps on disk. The catalog says where a record really is.
// Author: TASK-3
type ShardYerlesim struct {
	// kume lists the nodes and gives a gRPC client for each of them.
	kume *Kume
	// kopya is R, the number of nodes that store each record.
	kopya int
	// veri is the directory that holds katalog.log.
	veri string
	// recordCatalog lists every record that got OK and the nodes that hold it.
	recordCatalog *catalog
}

// YeniShardYerlesim loads the catalog from disk and prepares the placement.
// It refuses an R outside 1 to 4, because a catalog record has room for at
// most 4 node ids. It does not need live nodes: after a restart every node
// counts as dead until its next heartbeat.
// Author: TASK-3
// Time: O(n) for n records in the catalog.
// Space: O(n) for the index of the catalog.
// Syscalls: those of openCatalogAt
func YeniShardYerlesim(kume *Kume, kopya int, veri string) (*ShardYerlesim, error) {
	if kopya < 1 || kopya > maxReplicaCount {
		return nil, fmt.Errorf("KOPYA must be between 1 and %d, got %d", maxReplicaCount, kopya)
	}
	recordCatalog, openError := openCatalogAt(veri)
	if openError != nil {
		return nil, fmt.Errorf("open the catalog in %s: %w", veri, openError)
	}
	return &ShardYerlesim{kume: kume, kopya: kopya, veri: veri, recordCatalog: recordCatalog}, nil
}

// shardOf returns the shard of a record id, from 0 to shardCount-1. It
// hashes the id with FNV-1a, so that ids with a pattern (0, 2, 4, ...) still
// fill all shards evenly, and keeps the top byte of the hash. The low byte
// is not used because it is uneven for some patterns, for example ids that
// go up by 257.
// Author: TASK-3
// Time: O(1).
// Space: O(1).
// Syscalls: none
func shardOf(id uint64) int {
	var idBytes [8]byte
	binary.LittleEndian.PutUint64(idBytes[:], id)
	idHash := fnv.New64a()
	_, _ = idHash.Write(idBytes[:])
	return int(idHash.Sum64() >> shardHashShift)
}

// nodesOfShard returns the nodes that should store a shard: replicaCount
// neighbors in the node list, starting at position shard and going back to
// the first node after the last one. Positions in the list start at 0, node
// ids start at 1. With the 5 nodes 1 to 5 and 2 copies, shard 3 takes the
// nodes at positions 3 and 4, which are nodes 4 and 5, and shard 4 takes
// positions 4 and 0, which are nodes 5 and 1. The nodes must be sorted by
// id, as Kume.Uyeler returns them, so that the same list always gives the
// same answer. With fewer nodes than replicaCount it returns every node once.
// Author: TASK-3
// Time: O(r) for r copies.
// Space: O(r) for the returned list.
// Syscalls: none
func nodesOfShard(shard int, nodes []Uye, replicaCount int) []Uye {
	chosenCount := min(replicaCount, len(nodes))
	chosenNodes := make([]Uye, 0, chosenCount)
	for offset := range chosenCount {
		chosenNodes = append(chosenNodes, nodes[(shard+offset)%len(nodes)])
	}
	return chosenNodes
}

// Ekle adds a record to R nodes and then to the catalog.
// Not written yet: it returns ErrYapilmadi.
// Author: TASK-3
// Time: O(1).
// Space: O(1).
// Syscalls: none
func (y *ShardYerlesim) Ekle(ctx context.Context, id uint64, metin string, v []byte) error {
	return ErrYapilmadi
}

// Getir returns the text of a record from one of the nodes that hold it.
// Not written yet: it returns ErrYapilmadi.
// Author: TASK-3
// Time: O(1).
// Space: O(1).
// Syscalls: none
func (y *ShardYerlesim) Getir(ctx context.Context, id uint64) (string, error) {
	return "", ErrYapilmadi
}

// Sor returns the k records closest to the question vector v.
// Not written yet: it returns ErrYapilmadi.
// Author: TASK-3
// Time: O(1).
// Space: O(1).
// Syscalls: none
func (y *ShardYerlesim) Sor(ctx context.Context, v []byte, k int) ([]vektor.Sonuc, int, int, error) {
	return nil, 0, 0, ErrYapilmadi
}

// Toplam returns the number of records in the catalog.
// Author: TASK-3
// Time: O(1).
// Space: O(1).
// Syscalls: none
func (y *ShardYerlesim) Toplam() int {
	return int(y.recordCatalog.count())
}
