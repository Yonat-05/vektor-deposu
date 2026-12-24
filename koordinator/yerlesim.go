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
//   - context: Context and WithTimeout for the time limits of a request
//   - encoding/binary: LittleEndian to turn an id into the bytes to hash
//   - errors: New for the error values, Join when an abort fails
//   - fmt: Errorf for the errors of YeniShardYerlesim and Ekle
//   - hash/fnv: New64a, the hash that maps an id to a shard
//   - slices: Clone and Contains for the lists of nodes
//   - sync: WaitGroup to wait for the parallel Kaydet calls
//   - time: Second for the time limits
//   - vektordeposu/kumepb: KaydetIstek, the request that stores a record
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
	"slices"
	"sync"
	"time"

	"vektordeposu/kumepb"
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

// Time limits of the requests to the nodes, from the assignment (6.2).
const (
	// saveTimeout is how long one node may take to confirm a Kaydet. A node
	// that hangs costs this much, not the whole ADD.
	saveTimeout = 3 * time.Second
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

// Ekle adds a record to R nodes and then to the catalog. First it reserves
// the id in the catalog: ErrVar if the id is stored or another ADD for it is
// running, so of two ADDs for one id at the same time only one goes on. With
// fewer than R live nodes it gives up before sending anything. Otherwise
// collectCopies sends Kaydet to the nodes in groups until R confirm or too
// few nodes are left to reach R, and when R confirmed, the nodes that
// confirmed are committed: the catalog record is fsynced before
// nil, which the client sees as OK. When R copies cannot be collected the
// reservation is ended with abort and the result is ErrYetersizKopya. A
// commit error is returned wrapped with the id, and abort is never called
// after commit, because commit already ended the reservation.
// Author: TASK-3
// Time: O(n * r) for n known nodes and r copies, plus at most n groups of
// up to saveTimeout each and one fsync.
// Space: O(n).
// Syscalls: pwrite64 and fsync through catalog.commit
func (placement *ShardYerlesim) Ekle(ctx context.Context, id uint64, text string, vector []byte) error {
	if reserveError := placement.recordCatalog.reserve(id); reserveError != nil {
		return reserveError
	}
	candidates := candidateNodes(shardOf(id), placement.kume.Uyeler(), placement.kopya)
	if len(candidates) < placement.kopya {
		return placement.cancelAdd(id)
	}
	saveRequest := &kumepb.KaydetIstek{Id: id, Metin: text, Vektor: vector}
	confirmedNodeIDs := placement.collectCopies(ctx, saveRequest, candidates)
	if len(confirmedNodeIDs) < placement.kopya {
		return placement.cancelAdd(id)
	}
	if commitError := placement.recordCatalog.commit(id, confirmedNodeIDs); commitError != nil {
		return fmt.Errorf("add id %d to the catalog: %w", id, commitError)
	}
	return nil
}

// cancelAdd ends the reservation of an ADD that could not collect R copies
// and returns ErrYetersizKopya. abort fails only when the reservation is
// missing, which would be a bug; that error is joined to ErrYetersizKopya,
// so the client still gets ERROR YETERSIZ_KOPYA and the log shows both.
// Author: TASK-3
// Time: O(1).
// Space: O(1).
// Syscalls: none
func (placement *ShardYerlesim) cancelAdd(id uint64) error {
	if abortError := placement.recordCatalog.abort(id); abortError != nil {
		return errors.Join(ErrYetersizKopya, abortError)
	}
	return ErrYetersizKopya
}

// liveNodesOf returns the nodes that are marked CANLI, in the same order.
// Author: TASK-3
// Time: O(n) for n nodes.
// Space: O(n) for the returned list.
// Syscalls: none
func liveNodesOf(nodes []Uye) []Uye {
	liveNodes := make([]Uye, 0, len(nodes))
	for _, node := range nodes {
		if node.Canli {
			liveNodes = append(liveNodes, node)
		}
	}
	return liveNodes
}

// backupOrder returns the live nodes turned round, so that the list starts
// at position (shard / allNodeCount) % len(liveNodes) and goes back to the
// first node after the last one. Why this start: a dead node holds every
// allNodeCount-th shard of the map, and for those shards shard /
// allNodeCount goes 0, 1, 2, ..., so the start walks along the live list and
// the share of the dead node is spread over all live nodes instead of
// falling on one neighbor. allNodeCount is the number of known nodes, dead
// ones included. With no live node the list is empty.
// Author: TASK-3
// Time: O(l) for l live nodes.
// Space: O(l) for the returned list.
// Syscalls: none
func backupOrder(shard, allNodeCount int, liveNodes []Uye) []Uye {
	if len(liveNodes) == 0 {
		return nil
	}
	startPosition := (shard / allNodeCount) % len(liveNodes)
	return append(slices.Clone(liveNodes[startPosition:]), liveNodes[:startPosition]...)
}

// candidateNodes returns every live node once, in the order Ekle tries them:
// first the shard's map nodes that are live, in map order, then the other
// live nodes in backupOrder. A map node that is marked OLU is left out, so
// the first replicaCount candidates already hold its backup and no time is
// lost on a node known to be dead. allNodes must be one snapshot of
// Kume.Uyeler, so that the map and the live list agree.
// Author: TASK-3
// Time: O(n * r) for n known nodes and r copies.
// Space: O(n) for the returned list.
// Syscalls: none
func candidateNodes(shard int, allNodes []Uye, replicaCount int) []Uye {
	liveMapNodes := liveNodesOf(nodesOfShard(shard, allNodes, replicaCount))
	candidates := slices.Clone(liveMapNodes)
	for _, backupNode := range backupOrder(shard, len(allNodes), liveNodesOf(allNodes)) {
		if !slices.Contains(liveMapNodes, backupNode) {
			candidates = append(candidates, backupNode)
		}
	}
	return candidates
}

// collectCopies sends the record to the candidates in groups until R nodes
// confirmed, and returns the ids of the nodes that confirmed, in candidate
// order. missingCopies is R minus the nodes that confirmed so far, and each
// group goes to the next missingCopies candidates: the first group holds R
// nodes, and a later group only replaces the copies that failed, so no more
// than R copies are made. The calls of one group run in parallel, and the
// next group starts when the whole group has answered. nextCandidate is the
// position of the first candidate not tried yet, so no node is tried twice.
// The loop stops for one of two reasons: missingCopies is 0, because R nodes
// confirmed; or fewer candidates are left than copies are missing, because R
// can no longer be reached, and sending to the rest would only leave useless
// copies and could cost up to saveTimeout more. The second check also keeps
// every group inside the candidate list.
// Author: TASK-3
// Time: O(c) for c candidates, plus at most c groups of up to saveTimeout.
// Space: O(c).
// Syscalls: none of its own; see saveOnNode
func (placement *ShardYerlesim) collectCopies(ctx context.Context, saveRequest *kumepb.KaydetIstek, candidates []Uye) []uint32 {
	confirmedNodeIDs := make([]uint32, 0, placement.kopya)
	nextCandidate := 0
	for {
		missingCopies := placement.kopya - len(confirmedNodeIDs)
		if missingCopies == 0 || len(candidates)-nextCandidate < missingCopies {
			return confirmedNodeIDs
		}
		groupEnd := nextCandidate + missingCopies
		groupConfirmed := placement.saveOnNodes(ctx, saveRequest, candidates[nextCandidate:groupEnd])
		confirmedNodeIDs = append(confirmedNodeIDs, groupConfirmed...)
		nextCandidate = groupEnd
	}
}

// saveOnNodes sends the record to every node of one group at the same time,
// one goroutine per node, waits until each node has confirmed, failed or
// timed out, and returns the ids of the nodes that confirmed, in group
// order. Each goroutine writes only its own entry of saveErrors, so no lock
// is needed. The goroutines only read saveRequest, which gRPC allows.
// Author: TASK-3
// Time: O(g) for g nodes in the group, plus up to saveTimeout of waiting.
// Space: O(g).
// Syscalls: none of its own; see saveOnNode
func (placement *ShardYerlesim) saveOnNodes(ctx context.Context, saveRequest *kumepb.KaydetIstek, groupNodes []Uye) []uint32 {
	saveErrors := make([]error, len(groupNodes))
	var saveCalls sync.WaitGroup
	for position, node := range groupNodes {
		saveCalls.Go(func() {
			saveErrors[position] = placement.saveOnNode(ctx, saveRequest, node)
		})
	}
	saveCalls.Wait()
	confirmedNodeIDs := make([]uint32, 0, len(groupNodes))
	for position, node := range groupNodes {
		if saveErrors[position] == nil {
			confirmedNodeIDs = append(confirmedNodeIDs, node.ID)
		}
	}
	return confirmedNodeIDs
}

// saveOnNode sends one Kaydet to the node and waits at most saveTimeout for
// its confirmation. The node confirms only after it fsynced the record. A
// node the cluster does not know, a failed call and a timeout all return an
// error, and the caller counts the node as failed.
// Author: TASK-3
// Time: O(1), plus up to saveTimeout of waiting.
// Space: O(1).
// Syscalls: none in this goroutine; gRPC's own goroutines write the request
// to the node's socket and read the reply
func (placement *ShardYerlesim) saveOnNode(ctx context.Context, saveRequest *kumepb.KaydetIstek, node Uye) error {
	nodeClient, clientError := placement.kume.Istemci(node.ID)
	if clientError != nil {
		return clientError
	}
	saveContext, cancelSave := context.WithTimeout(ctx, saveTimeout)
	defer cancelSave()
	_, saveError := nodeClient.Kaydet(saveContext, saveRequest)
	return saveError
}

// Getir returns the text of a record from one of the nodes that hold it.
// Not written yet: it returns ErrYapilmadi.
// Author: TASK-3
// Time: O(1).
// Space: O(1).
// Syscalls: none
func (placement *ShardYerlesim) Getir(ctx context.Context, id uint64) (string, error) {
	return "", ErrYapilmadi
}

// Sor returns the k records closest to the question vector v.
// Not written yet: it returns ErrYapilmadi.
// Author: TASK-3
// Time: O(1).
// Space: O(1).
// Syscalls: none
func (placement *ShardYerlesim) Sor(ctx context.Context, questionVector []byte, resultCount int) ([]vektor.Sonuc, int, int, error) {
	return nil, 0, 0, ErrYapilmadi
}

// Toplam returns the number of records in the catalog.
// Author: TASK-3
// Time: O(1).
// Space: O(1).
// Syscalls: none
func (placement *ShardYerlesim) Toplam() int {
	return int(placement.recordCatalog.count())
}
