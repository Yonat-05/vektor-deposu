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
//   - maps: Values to take the merged results of Sor out of their map
//   - slices: Clone, Contains and ContainsFunc for the lists of nodes,
//     Collect to turn the merged results into a list
//   - sync: WaitGroup to wait for the parallel Kaydet and Ara calls
//   - time: Second for the time limits
//   - vektordeposu/kumepb: KaydetIstek, the request that stores a record,
//     GetirIstek, the request that reads one, AraIstek, the request that
//     searches a node, and Sonuc, one result of a node
//   - vektordeposu/vektor: Sonuc, one search result, and EnIyiK, which
//     keeps the best k of them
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
	"maps"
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

// Time limits of the requests to the nodes, from the assignment (6.2, 6.4,
// 6.5).
const (
	// saveTimeout is how long one node may take to confirm a Kaydet. A node
	// that hangs costs this much, not the whole ADD.
	saveTimeout = 3 * time.Second
	// getTimeout is how long one node may take to send back a record in
	// Getir. A node that hangs costs this much, then the next copy is tried.
	getTimeout = time.Second
	// askTimeout is how long one node may take to send back its results in
	// Sor. All nodes are asked at the same time, so a node that hangs costs
	// this much for the whole ASK, not for each node.
	askTimeout = 2 * time.Second
)

// maxNodeResultCount is the largest number of results a node gives for one
// Ara; the node refuses a larger K.
const maxNodeResultCount = 100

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
// First it looks the id up in the catalog: an id that is not there gives
// ErrBulunamadi and no node is asked, even if a node holds a leftover copy
// of a failed ADD. Then it asks the nodes the catalog lists, never the
// shard map, one at a time in the order of liveFirst: the copies marked
// CANLI first, then the ones marked OLU, because after a coordinator
// restart every node is OLU for a few seconds although it is alive. The
// first copy that sends back the record gives the answer. When no copy
// does, the result is ErrErisilemez, also when every copy answered "not
// found", because the catalog says the record exists.
// Author: TASK-3
// Time: O(n) for n known nodes, plus up to getTimeout for each copy tried.
// Space: O(n) for the snapshot of the nodes.
// Syscalls: none of its own; see readFromNode
func (placement *ShardYerlesim) Getir(ctx context.Context, id uint64) (string, error) {
	copyNodeIDs, isInCatalog := placement.recordCatalog.lookup(id)
	if !isInCatalog {
		return "", ErrBulunamadi
	}
	for _, nodeID := range liveFirst(copyNodeIDs, placement.kume.Uyeler()) {
		if text, wasRead := placement.readFromNode(ctx, id, nodeID); wasRead {
			return text, nil
		}
	}
	return "", ErrErisilemez
}

// liveFirst returns the copies in the order Getir tries them: the nodes
// marked CANLI first, then all the others, and inside each group the order
// of the catalog stays. A node id that allNodes does not hold counts as not
// live, so it comes last. allNodes must be one snapshot of Kume.Uyeler.
// copyNodeIDs is the list of nodes that hold the record, as the catalog
// gives it. With the copies [2, 4, 1] and node 4 marked OLU, the order is
// [2, 1, 4].
// Author: TASK-3
// Time: O(c * n) for c copies and n known nodes.
// Space: O(c) for the returned list.
// Syscalls: none
func liveFirst(copyNodeIDs []uint32, allNodes []Uye) []uint32 {
	liveCopies := make([]uint32, 0, len(copyNodeIDs))
	otherCopies := make([]uint32, 0, len(copyNodeIDs))
	for _, nodeID := range copyNodeIDs {
		isLive := slices.ContainsFunc(allNodes, func(node Uye) bool {
			return node.ID == nodeID && node.Canli
		})
		if isLive {
			liveCopies = append(liveCopies, nodeID)
		} else {
			otherCopies = append(otherCopies, nodeID)
		}
	}
	return append(liveCopies, otherCopies...)
}

// readFromNode asks one node for the record and waits at most getTimeout
// for its answer. It returns the text and true only when the node sent the
// record back. A node the cluster does not know, a failed call, a timeout
// and a "not found" answer all return false, and Getir tries the next copy.
// "Not found" counts as a failure because a restarted memory node is alive
// but empty, while the next copy still has the record.
// Author: TASK-3
// Time: O(1), plus up to getTimeout of waiting.
// Space: O(1) besides the returned text.
// Syscalls: none in this goroutine; gRPC's own goroutines write the request
// to the node's socket and read the reply
func (placement *ShardYerlesim) readFromNode(ctx context.Context, id uint64, nodeID uint32) (string, bool) {
	nodeClient, clientError := placement.kume.Istemci(nodeID)
	if clientError != nil {
		return "", false
	}
	getContext, cancelGet := context.WithTimeout(ctx, getTimeout)
	defer cancelGet()
	getReply, getError := nodeClient.Getir(getContext, &kumepb.GetirIstek{Id: id})
	if getError != nil || !getReply.Bulundu {
		return "", false
	}
	return getReply.Metin, true
}

// Sor returns the resultCount records closest to the question vector, the
// number of nodes that answered and the number of nodes asked; the client
// sees the two numbers as "RESULTS n 4/5". It asks only the nodes marked
// CANLI, all at the same time, and each node for nodeResultCount results,
// more than resultCount, so that the ids dropped by mergeResults leave room
// for others. mergeResults keeps each id once and only the ids in the
// catalog, and vektor.EnIyiK keeps the best resultCount of them. A node that
// fails or does not answer in askTimeout only lowers the first number. When
// no node answers, the list is empty and the error is nil, so the client
// sees "RESULTS 0 0/5". With 5 live nodes and resultCount 10, each node
// sends its best 20, and the best 10 of all of them are returned.
// Author: TASK-3
// Time: O(n * m) for n known nodes and m = nodeResultCount(resultCount),
// plus up to askTimeout of waiting.
// Space: O(n * m) for the results of every node.
// Syscalls: none of its own; see askNode
func (placement *ShardYerlesim) Sor(ctx context.Context, questionVector []byte, resultCount int) ([]vektor.Sonuc, int, int, error) {
	liveNodes := liveNodesOf(placement.kume.Uyeler())
	askRequest := &kumepb.AraIstek{Vektor: questionVector, K: nodeResultCount(resultCount)}
	nodeResults, answeredCount := placement.askNodes(ctx, askRequest, liveNodes)
	mergedResults := placement.mergeResults(nodeResults)
	return vektor.EnIyiK(mergedResults, resultCount), answeredCount, len(liveNodes), nil
}

// nodeResultCount returns how many results Sor asks from each node: twice
// resultCount, but at most maxNodeResultCount, because a node refuses more.
// Why twice: a node may hold leftover records of failed ADDs, which
// mergeResults drops; asking for more keeps resultCount real records even
// when some of the node's best ones are leftovers. resultCount must be at
// least 1, as the client protocol checks.
// Author: TASK-3
// Time: O(1).
// Space: O(1).
// Syscalls: none
func nodeResultCount(resultCount int) uint32 {
	return uint32(min(2*resultCount, maxNodeResultCount))
}

// askNodes sends the search to every node of the list at the same time, one
// goroutine per node, waits until each node has answered, failed or timed
// out, and returns the results of every node, in list order, and how many
// nodes answered. A node that failed has no results in the list. Each
// goroutine writes only its own entry of nodeResults and askErrors, so no
// lock is needed. The goroutines only read askRequest, which gRPC allows.
// Author: TASK-3
// Time: O(n) for n nodes, plus up to askTimeout of waiting.
// Space: O(n * m) for m results from each node.
// Syscalls: none of its own; see askNode
func (placement *ShardYerlesim) askNodes(ctx context.Context, askRequest *kumepb.AraIstek, nodes []Uye) ([][]*kumepb.Sonuc, int) {
	nodeResults := make([][]*kumepb.Sonuc, len(nodes))
	askErrors := make([]error, len(nodes))
	var askCalls sync.WaitGroup
	for position, node := range nodes {
		askCalls.Go(func() {
			nodeResults[position], askErrors[position] = placement.askNode(ctx, askRequest, node)
		})
	}
	askCalls.Wait()
	answeredCount := 0
	for _, askError := range askErrors {
		if askError == nil {
			answeredCount++
		}
	}
	return nodeResults, answeredCount
}

// askNode sends one Ara to the node and waits at most askTimeout for its
// results. The node searches only its own records and returns its best K,
// leftover records of failed ADDs included. A node the cluster does not
// know, a failed call and a timeout all return an error and no results.
// Author: TASK-3
// Time: O(1), plus up to askTimeout of waiting.
// Space: O(1) besides the returned results.
// Syscalls: none in this goroutine; gRPC's own goroutines write the request
// to the node's socket and read the reply
func (placement *ShardYerlesim) askNode(ctx context.Context, askRequest *kumepb.AraIstek, node Uye) ([]*kumepb.Sonuc, error) {
	nodeClient, clientError := placement.kume.Istemci(node.ID)
	if clientError != nil {
		return nil, clientError
	}
	askContext, cancelAsk := context.WithTimeout(ctx, askTimeout)
	defer cancelAsk()
	askReply, askError := nodeClient.Ara(askContext, askRequest)
	if askError != nil {
		return nil, askError
	}
	return askReply.Sonuclar, nil
}

// mergeResults puts the results of all nodes into one list. It drops every
// id that is not in the catalog, because the client never got OK for it: a
// leftover of a failed ADD, or an ADD that is still running. It keeps each
// id once, because with R copies up to R nodes return the same record. The
// copies of a record hold the same vector, so the nodes give them the same
// score, and the first one seen stays. The score comparison (the higher
// score stays) only matters when one id was stored with two different
// texts, which the assignment rules out (2.2: an id is added once and never
// changes); without it the answer would be the same. It costs one float
// comparison, so it is not a reason for a slow ASK. The list is not sorted;
// vektor.EnIyiK sorts it.
// Author: TASK-3
// Time: O(t) for t results in all.
// Space: O(t) for the map and the returned list.
// Syscalls: none
func (placement *ShardYerlesim) mergeResults(nodeResults [][]*kumepb.Sonuc) []vektor.Sonuc {
	bestByID := make(map[uint64]vektor.Sonuc)
	for _, results := range nodeResults {
		for _, result := range results {
			if _, isInCatalog := placement.recordCatalog.lookup(result.Id); !isInCatalog {
				continue
			}
			if keptResult, isKept := bestByID[result.Id]; isKept && keptResult.Skor >= result.Skor {
				continue
			}
			bestByID[result.Id] = vektor.Sonuc{ID: result.Id, Skor: result.Skor, Metin: result.Metin}
		}
	}
	return slices.Collect(maps.Values(bestByID))
}

// Toplam returns the number of records in the catalog.
// Author: TASK-3
// Time: O(1).
// Space: O(1).
// Syscalls: none
func (placement *ShardYerlesim) Toplam() int {
	return int(placement.recordCatalog.count())
}
