// File: koordinator/yerlesim_test.go
// Author: TASK-3
// Purpose: Tests for ShardYerlesim: the id to shard and shard to node
//   functions, the balance over 10,000 ids, the constructor, restarting
//   the coordinator, the order in which Ekle tries the nodes, Ekle itself
//   with working, stopped and hanging nodes, the order in which Getir
//   tries the copies, Getir itself with stopped, empty, hanging and OLU
//   copies, how many results Sor asks from each node, and Sor itself with
//   copied records, leftovers, stopped, hanging and OLU nodes. It also
//   holds the helper that starts storage nodes inside the test process;
//   they speak real gRPC on a local port and keep their records in memory.
// Imports:
//   - context: Background for the calls to the cluster and the nodes,
//     Context for the hanging node
//   - errors: Is to check the errors of Ekle and Getir
//   - net: Listen on a free local port for each node
//   - slices: Equal and Contains for lists of node ids
//   - sync: OnceFunc so that a node can be stopped twice safely, WaitGroup
//     for simultaneous ADDs
//   - testing: T for the tests
//   - time: NewTicker for the heartbeats, Now and Since to time an ADD, a
//     GET and an ASK
//   - google.golang.org/grpc: NewServer for the nodes
//   - vektordeposu/dugum: Sunucu and BellekDepo, the node under the gRPC server
//   - vektordeposu/kumepb: the gRPC messages and RegisterDugumServer
//   - vektordeposu/vektor: Bayt, the size of a vector in bytes, Boyut, its
//     number of floats, and Kodla to turn floats into a vector
// Exports:
//   - none

package koordinator

import (
	"context"
	"errors"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"

	"vektordeposu/dugum"
	"vektordeposu/kumepb"
	"vektordeposu/vektor"
)

// testNode is one storage node that runs inside the test process.
// Author: TASK-3
type testNode struct {
	// nodeID is the id that the cluster gave to the node.
	nodeID uint32
	// store holds the records of the node, so a test can look inside.
	store *dugum.BellekDepo
	// stop ends the gRPC server and the heartbeats, like a killed node.
	stop func()
}

// newTestCluster opens a Kume in dataDirectory.
// Author: TASK-3
// Time: O(n) for n nodes in uyeler.txt.
// Space: O(n).
// Syscalls: those of YeniKume
func newTestCluster(testState *testing.T, dataDirectory string) *Kume {
	testState.Helper()
	cluster, clusterError := YeniKume(dataDirectory)
	if clusterError != nil {
		testState.Fatal(clusterError)
	}
	return cluster
}

// startTestNodes starts nodeCount storage nodes on free local ports and adds
// them to the cluster. They send heartbeats until the test ends or stops them.
// Author: TASK-3
// Time: O(n) for n nodes.
// Space: O(n).
// Syscalls: socket, bind, listen and those of Kume.UyeOl, for each node
func startTestNodes(testState *testing.T, cluster *Kume, nodeCount int) []*testNode {
	testState.Helper()
	nodes := make([]*testNode, 0, nodeCount)
	for range nodeCount {
		nodes = append(nodes, startTestNode(testState, cluster))
	}
	return nodes
}

// startTestNode starts one normal storage node, which keeps its records in
// memory.
// Author: TASK-3
// Time: O(1).
// Space: O(1).
// Syscalls: those of serveTestNode
func startTestNode(testState *testing.T, cluster *Kume) *testNode {
	testState.Helper()
	store := dugum.YeniBellekDepo()
	return serveTestNode(testState, cluster, &dugum.Sunucu{Depo: store}, store)
}

// hangingNodeServer is a node that accepts a Kaydet, a Getir or an Ara and
// never answers it, like a frozen process. The call ends only when the
// caller gives up.
// Author: TASK-3
type hangingNodeServer struct {
	// UnimplementedDugumServer answers every other call with an error.
	kumepb.UnimplementedDugumServer
}

// Kaydet waits until the caller's time limit ends and returns its error.
// Author: TASK-3
// Time: O(1), plus the caller's time limit.
// Space: O(1).
// Syscalls: none
func (server *hangingNodeServer) Kaydet(ctx context.Context, _ *kumepb.KaydetIstek) (*kumepb.KaydetCevap, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// Getir waits until the caller's time limit ends and returns its error.
// Author: TASK-3
// Time: O(1), plus the caller's time limit.
// Space: O(1).
// Syscalls: none
func (server *hangingNodeServer) Getir(ctx context.Context, _ *kumepb.GetirIstek) (*kumepb.GetirCevap, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// Ara waits until the caller's time limit ends and returns its error.
// Author: TASK-3
// Time: O(1), plus the caller's time limit.
// Space: O(1).
// Syscalls: none
func (server *hangingNodeServer) Ara(ctx context.Context, _ *kumepb.AraIstek) (*kumepb.AraCevap, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// startHangingTestNode starts a node that never answers a Kaydet, a Getir
// or an Ara. It is still CANLI, because it sends heartbeats.
// Author: TASK-3
// Time: O(1).
// Space: O(1).
// Syscalls: those of serveTestNode
func startHangingTestNode(testState *testing.T, cluster *Kume) *testNode {
	testState.Helper()
	return serveTestNode(testState, cluster, &hangingNodeServer{}, dugum.YeniBellekDepo())
}

// serveTestNode serves nodeServer over gRPC on a free local port, adds the
// node to the cluster and registers the cleanup that stops it. store gives
// the record count of the heartbeats.
// Author: TASK-3
// Time: O(1).
// Space: O(1).
// Syscalls: socket, bind, listen and those of Kume.UyeOl
func serveTestNode(testState *testing.T, cluster *Kume, nodeServer kumepb.DugumServer, store *dugum.BellekDepo) *testNode {
	testState.Helper()
	listener, listenError := net.Listen("tcp", "127.0.0.1:0")
	if listenError != nil {
		testState.Fatal(listenError)
	}
	server := grpc.NewServer()
	kumepb.RegisterDugumServer(server, nodeServer)
	go func() { _ = server.Serve(listener) }()

	stopHeartbeats := make(chan struct{})
	stopNode := sync.OnceFunc(func() {
		close(stopHeartbeats)
		server.Stop()
	})
	testState.Cleanup(stopNode)

	joinReply, joinError := cluster.UyeOl(context.Background(), &kumepb.UyeOlIstek{Adres: listener.Addr().String()})
	if joinError != nil {
		testState.Fatal(joinError)
	}
	node := &testNode{nodeID: joinReply.DugumId, store: store, stop: stopNode}
	go sendTestHeartbeats(cluster, node, stopHeartbeats)
	return node
}

// sendTestHeartbeats keeps a node CANLI until stopHeartbeats is closed.
// Author: TASK-3
// Time: O(1) for each heartbeat.
// Space: O(1).
// Syscalls: none
func sendTestHeartbeats(cluster *Kume, node *testNode, stopHeartbeats <-chan struct{}) {
	ticker := time.NewTicker(KalpAtisiAraligi)
	defer ticker.Stop()
	for {
		select {
		case <-stopHeartbeats:
			return
		case <-ticker.C:
			_, _ = cluster.KalpAtisi(context.Background(), &kumepb.KalpAtisiIstek{
				DugumId:     node.nodeID,
				KayitSayisi: uint64(node.store.Sayi()),
			})
		}
	}
}

// openTestPlacement opens a ShardYerlesim and registers the cleanup that
// closes its catalog.
// Author: TASK-3
// Time: O(n) for n records in the catalog.
// Space: O(n).
// Syscalls: those of YeniShardYerlesim; those of catalog.close at cleanup
func openTestPlacement(testState *testing.T, cluster *Kume, replicaCount int, dataDirectory string) *ShardYerlesim {
	testState.Helper()
	placement, openError := YeniShardYerlesim(cluster, replicaCount, dataDirectory)
	if openError != nil {
		testState.Fatal(openError)
	}
	testState.Cleanup(func() {
		if closeError := placement.recordCatalog.close(); closeError != nil {
			testState.Error(closeError)
		}
	})
	return placement
}

// makeNodeList returns a node list with the ids 1 to nodeCount, for the tests
// that need no running nodes.
// Author: TASK-3
// Time: O(n) for n nodes.
// Space: O(n).
// Syscalls: none
func makeNodeList(nodeCount int) []Uye {
	nodes := make([]Uye, 0, nodeCount)
	for position := range nodeCount {
		nodes = append(nodes, Uye{ID: uint32(position + 1)})
	}
	return nodes
}

// nodeIDsOf returns the ids of the nodes, in the same order.
// Author: TASK-3
// Time: O(n) for n nodes.
// Space: O(n).
// Syscalls: none
func nodeIDsOf(nodes []Uye) []uint32 {
	nodeIDs := make([]uint32, 0, len(nodes))
	for _, node := range nodes {
		nodeIDs = append(nodeIDs, node.ID)
	}
	return nodeIDs
}

// TestShardOfUsesEveryShard checks that every shard number is in range and
// that 10,000 ids leave no shard empty.
// Author: TASK-3
func TestShardOfUsesEveryShard(testState *testing.T) {
	var recordsPerShard [shardCount]int
	for id := range uint64(10_000) {
		shard := shardOf(id)
		if shard < 0 || shard >= shardCount {
			testState.Fatalf("shardOf(%d) = %d, want 0 to %d", id, shard, shardCount-1)
		}
		recordsPerShard[shard]++
	}
	for shard, recordCount := range recordsPerShard {
		if recordCount == 0 {
			testState.Errorf("shard %d got no record", shard)
		}
	}
}

// TestShardOfNeverChanges pins a few results. If one changes, records added
// before and after the change would follow two different maps.
// Author: TASK-3
func TestShardOfNeverChanges(testState *testing.T) {
	wantedShards := map[uint64]int{0: 168, 1: 137, 42: 255, 1<<64 - 1: 140}
	for id, wantedShard := range wantedShards {
		if shard := shardOf(id); shard != wantedShard {
			testState.Errorf("shardOf(%d) = %d, want %d", id, shard, wantedShard)
		}
	}
}

// TestNodesOfShard checks the chosen nodes for normal shards, for a shard
// that wraps around the end of the list, and when there are too few nodes.
// Author: TASK-3
func TestNodesOfShard(testState *testing.T) {
	testCases := []struct {
		name         string
		shard        int
		nodeCount    int
		replicaCount int
		wantedIDs    []uint32
	}{
		{"first shard", 0, 5, 2, []uint32{1, 2}},
		{"middle shard", 3, 5, 2, []uint32{4, 5}},
		{"wraps to the first node", 4, 5, 2, []uint32{5, 1}},
		{"last shard", 255, 5, 3, []uint32{1, 2, 3}},
		{"as many copies as nodes", 1, 3, 3, []uint32{2, 3, 1}},
		{"fewer nodes than copies", 1, 2, 3, []uint32{2, 1}},
		{"no nodes", 7, 0, 2, []uint32{}},
	}
	for _, testCase := range testCases {
		testState.Run(testCase.name, func(subtestState *testing.T) {
			chosenNodes := nodesOfShard(testCase.shard, makeNodeList(testCase.nodeCount), testCase.replicaCount)
			if chosenIDs := nodeIDsOf(chosenNodes); !slices.Equal(chosenIDs, testCase.wantedIDs) {
				subtestState.Errorf("got nodes %v, want %v", chosenIDs, testCase.wantedIDs)
			}
		})
	}
}

// TestShardMapIsBalanced places 10,000 ids and checks the rule of the
// assignment: every node holds between 0.8 and 1.2 times the average. It
// covers 3 to 8 nodes, 1 to 4 copies and ids with different steps.
// Author: TASK-3
func TestShardMapIsBalanced(testState *testing.T) {
	for _, idStep := range []uint64{1, 2, 10, 256, 257, 1000} {
		for nodeCount := 3; nodeCount <= 8; nodeCount++ {
			for replicaCount := 1; replicaCount <= min(maxReplicaCount, nodeCount); replicaCount++ {
				checkBalance(testState, idStep, nodeCount, replicaCount)
			}
		}
	}
}

// checkBalance places 10,000 ids that go up by idStep and reports every node
// whose record count is outside 0.8 to 1.2 times the average.
// Author: TASK-3
// Time: O(i * r) for i ids and r copies.
// Space: O(n) for n nodes.
// Syscalls: none
func checkBalance(testState *testing.T, idStep uint64, nodeCount, replicaCount int) {
	testState.Helper()
	const recordCount = 10_000
	nodes := makeNodeList(nodeCount)
	recordsPerNode := make(map[uint32]int, nodeCount)
	for index := range uint64(recordCount) {
		for _, node := range nodesOfShard(shardOf(index*idStep), nodes, replicaCount) {
			recordsPerNode[node.ID]++
		}
	}
	average := float64(recordCount*replicaCount) / float64(nodeCount)
	for _, node := range nodes {
		ratio := float64(recordsPerNode[node.ID]) / average
		if ratio < 0.8 || ratio > 1.2 {
			testState.Errorf("step %d, %d nodes, R=%d: node %d holds %.2f times the average",
				idStep, nodeCount, replicaCount, node.ID, ratio)
		}
	}
}

// TestShardMapIsTheSameAfterARestart checks that a restarted coordinator,
// which knows its nodes only from uyeler.txt, calculates the same map while
// every node still counts as dead.
// Author: TASK-3
func TestShardMapIsTheSameAfterARestart(testState *testing.T) {
	dataDirectory := testState.TempDir()
	cluster := newTestCluster(testState, dataDirectory)
	startTestNodes(testState, cluster, 5)
	restartedCluster := newTestCluster(testState, dataDirectory)
	if liveCount := len(restartedCluster.CanliUyeler()); liveCount != 0 {
		testState.Fatalf("%d nodes are live right after the restart, want 0", liveCount)
	}
	for shard := range shardCount {
		idsBefore := nodeIDsOf(nodesOfShard(shard, cluster.Uyeler(), 2))
		idsAfter := nodeIDsOf(nodesOfShard(shard, restartedCluster.Uyeler(), 2))
		if len(idsBefore) != 2 || !slices.Equal(idsBefore, idsAfter) {
			testState.Fatalf("shard %d was on nodes %v and is on %v after the restart", shard, idsBefore, idsAfter)
		}
	}
}

// TestYeniShardYerlesimChecksR checks that R from 1 to 4 is accepted, even
// with no nodes in the cluster, and that any other R is refused.
// Author: TASK-3
func TestYeniShardYerlesimChecksR(testState *testing.T) {
	cluster := newTestCluster(testState, testState.TempDir())
	for replicaCount := 1; replicaCount <= maxReplicaCount; replicaCount++ {
		openTestPlacement(testState, cluster, replicaCount, testState.TempDir())
	}
	for _, replicaCount := range []int{-1, 0, maxReplicaCount + 1} {
		if _, openError := YeniShardYerlesim(cluster, replicaCount, testState.TempDir()); openError == nil {
			testState.Errorf("R=%d was accepted", replicaCount)
		}
	}
}

// TestYeniShardYerlesimReportsACatalogError checks that the constructor fails
// when the data directory does not exist.
// Author: TASK-3
func TestYeniShardYerlesimReportsACatalogError(testState *testing.T) {
	cluster := newTestCluster(testState, testState.TempDir())
	if _, openError := YeniShardYerlesim(cluster, 2, testState.TempDir()+"/missing"); openError == nil {
		testState.Fatal("a missing data directory was accepted")
	}
}

// TestCatalogIsLoadedAfterARestart commits records, opens a second placement
// on the same directory without closing the first one, as after a kill -9,
// and checks that Toplam and lookup still see every record.
// Author: TASK-3
func TestCatalogIsLoadedAfterARestart(testState *testing.T) {
	const recordCount = 50
	dataDirectory := testState.TempDir()
	cluster := newTestCluster(testState, dataDirectory)
	placement := openTestPlacement(testState, cluster, 2, dataDirectory)
	if total := placement.Toplam(); total != 0 {
		testState.Fatalf("a new placement has Toplam %d, want 0", total)
	}
	for id := range uint64(recordCount) {
		if reserveError := placement.recordCatalog.reserve(id); reserveError != nil {
			testState.Fatal(reserveError)
		}
		if commitError := placement.recordCatalog.commit(id, []uint32{1, 2}); commitError != nil {
			testState.Fatal(commitError)
		}
	}
	restartedPlacement := openTestPlacement(testState, newTestCluster(testState, dataDirectory), 2, dataDirectory)
	if total := restartedPlacement.Toplam(); total != recordCount {
		testState.Fatalf("Toplam is %d after the restart, want %d", total, recordCount)
	}
	for id := range uint64(recordCount) {
		if nodeIDs, found := restartedPlacement.recordCatalog.lookup(id); !found || !slices.Equal(nodeIDs, []uint32{1, 2}) {
			testState.Fatalf("id %d: found %v on nodes %v, want nodes 1 and 2", id, found, nodeIDs)
		}
	}
}

// TestTestNodesStoreRecords checks the node helper: a record sent over gRPC
// to one node can be read back from it, is not on the others, and a stopped
// node gives an error.
// Author: TASK-3
func TestTestNodesStoreRecords(testState *testing.T) {
	cluster := newTestCluster(testState, testState.TempDir())
	nodes := startTestNodes(testState, cluster, 3)
	client, clientError := cluster.Istemci(nodes[0].nodeID)
	if clientError != nil {
		testState.Fatal(clientError)
	}
	saveRequest := &kumepb.KaydetIstek{Id: 7, Metin: "hello", Vektor: make([]byte, vektor.Bayt)}
	if _, saveError := client.Kaydet(context.Background(), saveRequest); saveError != nil {
		testState.Fatal(saveError)
	}
	readReply, readError := client.Getir(context.Background(), &kumepb.GetirIstek{Id: 7})
	if readError != nil || !readReply.Bulundu || readReply.Metin != "hello" {
		testState.Fatalf("got reply %v and error %v, want the saved text", readReply, readError)
	}
	recordCounts := []int{nodes[0].store.Sayi(), nodes[1].store.Sayi(), nodes[2].store.Sayi()}
	if !slices.Equal(recordCounts, []int{1, 0, 0}) {
		testState.Fatalf("the nodes hold %v records, want [1 0 0]", recordCounts)
	}
	nodes[0].stop()
	if _, readError := client.Getir(context.Background(), &kumepb.GetirIstek{Id: 7}); readError == nil {
		testState.Fatal("a stopped node still answered")
	}
}

// makeLiveNodeList returns a node list with the ids 1 to nodeCount, all
// CANLI except the ones in deadNodeIDs.
// Author: TASK-3
// Time: O(n * d) for n nodes and d dead nodes.
// Space: O(n).
// Syscalls: none
func makeLiveNodeList(nodeCount int, deadNodeIDs ...uint32) []Uye {
	nodes := makeNodeList(nodeCount)
	for position := range nodes {
		nodes[position].Canli = !slices.Contains(deadNodeIDs, nodes[position].ID)
	}
	return nodes
}

// idPlacedOn returns the smallest id that the shard map puts on the node, so
// that a test can make that node fail during the ADD of the id.
// Author: TASK-3
// Time: O(i * n) for i ids tried and n nodes.
// Space: O(r) for r copies.
// Syscalls: none
func idPlacedOn(testState *testing.T, cluster *Kume, nodeID uint32, replicaCount int) uint64 {
	testState.Helper()
	for id := range uint64(10_000) {
		if slices.Contains(nodeIDsOf(nodesOfShard(shardOf(id), cluster.Uyeler(), replicaCount)), nodeID) {
			return id
		}
	}
	testState.Fatalf("no id is placed on node %d", nodeID)
	return 0
}

// idNotPlacedOn returns the smallest id that the shard map does not put on
// the node, so that a test can make the map's nodes fail and check that the
// node was left alone.
// Author: TASK-3
// Time: O(i * n) for i ids tried and n nodes.
// Space: O(r) for r copies.
// Syscalls: none
func idNotPlacedOn(testState *testing.T, cluster *Kume, nodeID uint32, replicaCount int) uint64 {
	testState.Helper()
	for id := range uint64(10_000) {
		if !slices.Contains(nodeIDsOf(nodesOfShard(shardOf(id), cluster.Uyeler(), replicaCount)), nodeID) {
			return id
		}
	}
	testState.Fatalf("every id is placed on node %d", nodeID)
	return 0
}

// testVector returns a vector of the size that a node accepts.
// Author: TASK-3
// Time: O(1); always 1536 bytes.
// Space: O(1).
// Syscalls: none
func testVector() []byte {
	return make([]byte, vektor.Bayt)
}

// TestBackupOrder checks where the backup list starts, that it wraps
// around, that it holds only live nodes, and that no live node gives an
// empty list. All cases have 5 known nodes.
// Author: TASK-3
func TestBackupOrder(testState *testing.T) {
	testCases := []struct {
		name        string
		shard       int
		deadNodeIDs []uint32
		wantedIDs   []uint32
	}{
		{"shard 0 starts at the first node", 0, nil, []uint32{1, 2, 3, 4, 5}},
		{"shard 5 starts at the second node", 5, nil, []uint32{2, 3, 4, 5, 1}},
		{"shard 27 wraps to the first node", 27, nil, []uint32{1, 2, 3, 4, 5}},
		{"a dead node is left out", 10, []uint32{3}, []uint32{4, 5, 1, 2}},
		{"no live node", 3, []uint32{1, 2, 3, 4, 5}, []uint32{}},
	}
	for _, testCase := range testCases {
		testState.Run(testCase.name, func(subtestState *testing.T) {
			liveNodes := liveNodesOf(makeLiveNodeList(5, testCase.deadNodeIDs...))
			if backupIDs := nodeIDsOf(backupOrder(testCase.shard, 5, liveNodes)); !slices.Equal(backupIDs, testCase.wantedIDs) {
				subtestState.Errorf("got nodes %v, want %v", backupIDs, testCase.wantedIDs)
			}
		})
	}
}

// TestCandidateNodes checks the order in which Ekle tries the nodes: the live
// map nodes first, then the backups, every live node once, and never a node
// marked OLU. All cases have 5 known nodes and R = 2.
// Author: TASK-3
func TestCandidateNodes(testState *testing.T) {
	testCases := []struct {
		name        string
		shard       int
		deadNodeIDs []uint32
		wantedIDs   []uint32
	}{
		{"all live", 3, nil, []uint32{4, 5, 1, 2, 3}},
		{"backups start further on", 8, nil, []uint32{4, 5, 2, 3, 1}},
		{"second map node dead", 3, []uint32{4}, []uint32{5, 1, 2, 3}},
		{"first map node dead", 4, []uint32{5}, []uint32{1, 2, 3, 4}},
		{"no live node", 3, []uint32{1, 2, 3, 4, 5}, []uint32{}},
	}
	for _, testCase := range testCases {
		testState.Run(testCase.name, func(subtestState *testing.T) {
			candidates := candidateNodes(testCase.shard, makeLiveNodeList(5, testCase.deadNodeIDs...), 2)
			if candidateIDs := nodeIDsOf(candidates); !slices.Equal(candidateIDs, testCase.wantedIDs) {
				subtestState.Errorf("got nodes %v, want %v", candidateIDs, testCase.wantedIDs)
			}
		})
	}
}

// TestEkleStoresTheRecordOnRNodes adds one record with every node working and
// checks that exactly the map's nodes hold it and that the catalog lists them.
// Author: TASK-3
func TestEkleStoresTheRecordOnRNodes(testState *testing.T) {
	const recordID = 42
	dataDirectory := testState.TempDir()
	cluster := newTestCluster(testState, dataDirectory)
	nodes := startTestNodes(testState, cluster, 5)
	placement := openTestPlacement(testState, cluster, 2, dataDirectory)
	if addError := placement.Ekle(context.Background(), recordID, "hello", testVector()); addError != nil {
		testState.Fatal(addError)
	}
	mapNodeIDs := nodeIDsOf(nodesOfShard(shardOf(recordID), cluster.Uyeler(), 2))
	if catalogNodeIDs, found := placement.recordCatalog.lookup(recordID); !found || !slices.Equal(catalogNodeIDs, mapNodeIDs) {
		testState.Fatalf("the catalog has found=%v, nodes %v; want nodes %v", found, catalogNodeIDs, mapNodeIDs)
	}
	for _, node := range nodes {
		text, found, _ := node.store.Getir(recordID)
		if shouldHold := slices.Contains(mapNodeIDs, node.nodeID); found != shouldHold || (found && text != "hello") {
			testState.Errorf("node %d has found=%v, text %q; want found=%v", node.nodeID, found, text, shouldHold)
		}
	}
}

// TestEkleRefusesAKnownID checks that a second ADD of the same id gets ErrVar
// and leaves one record in the catalog.
// Author: TASK-3
func TestEkleRefusesAKnownID(testState *testing.T) {
	dataDirectory := testState.TempDir()
	cluster := newTestCluster(testState, dataDirectory)
	startTestNodes(testState, cluster, 3)
	placement := openTestPlacement(testState, cluster, 2, dataDirectory)
	if addError := placement.Ekle(context.Background(), 7, "hello", testVector()); addError != nil {
		testState.Fatal(addError)
	}
	if addError := placement.Ekle(context.Background(), 7, "hello again", testVector()); !errors.Is(addError, ErrVar) {
		testState.Fatalf("the second ADD returned %v, want ErrVar", addError)
	}
	if total := placement.Toplam(); total != 1 {
		testState.Fatalf("Toplam is %d, want 1", total)
	}
}

// TestEkleLetsOneOfManySimultaneousAddsWin sends 20 ADDs of one id at the
// same time and checks that exactly one succeeds and the others get ErrVar.
// Author: TASK-3
func TestEkleLetsOneOfManySimultaneousAddsWin(testState *testing.T) {
	const addCount = 20
	dataDirectory := testState.TempDir()
	cluster := newTestCluster(testState, dataDirectory)
	startTestNodes(testState, cluster, 3)
	placement := openTestPlacement(testState, cluster, 2, dataDirectory)
	addErrors := make([]error, addCount)
	var adds sync.WaitGroup
	for position := range addCount {
		adds.Go(func() {
			addErrors[position] = placement.Ekle(context.Background(), 7, "hello", testVector())
		})
	}
	adds.Wait()
	successCount := 0
	for _, addError := range addErrors {
		if addError == nil {
			successCount++
		} else if !errors.Is(addError, ErrVar) {
			testState.Errorf("an ADD returned %v, want nil or ErrVar", addError)
		}
	}
	if successCount != 1 || placement.Toplam() != 1 {
		testState.Fatalf("%d ADDs succeeded and Toplam is %d, want 1 and 1", successCount, placement.Toplam())
	}
}

// TestEkleReplacesAStoppedNode stops one of the map's nodes, which stays
// CANLI until its heartbeats are missed, and checks that a backup node gets
// the copy in its place.
// Author: TASK-3
func TestEkleReplacesAStoppedNode(testState *testing.T) {
	dataDirectory := testState.TempDir()
	cluster := newTestCluster(testState, dataDirectory)
	stoppedNode := startTestNodes(testState, cluster, 4)[0]
	placement := openTestPlacement(testState, cluster, 2, dataDirectory)
	recordID := idPlacedOn(testState, cluster, stoppedNode.nodeID, 2)
	stoppedNode.stop()
	if member, _ := cluster.Uye(stoppedNode.nodeID); !member.Canli {
		testState.Fatal("the stopped node is already OLU; the test needs it CANLI")
	}
	if addError := placement.Ekle(context.Background(), recordID, "hello", testVector()); addError != nil {
		testState.Fatal(addError)
	}
	catalogNodeIDs, found := placement.recordCatalog.lookup(recordID)
	if !found || len(catalogNodeIDs) != 2 || slices.Contains(catalogNodeIDs, stoppedNode.nodeID) {
		testState.Fatalf("the catalog has found=%v, nodes %v; want 2 nodes without node %d", found, catalogNodeIDs, stoppedNode.nodeID)
	}
}

// TestEkleGivesUpWithTooFewLiveNodes checks that with fewer live nodes than R
// the ADD fails before anything is sent, and that the id can be added later,
// which shows that the reservation was ended.
// Author: TASK-3
func TestEkleGivesUpWithTooFewLiveNodes(testState *testing.T) {
	dataDirectory := testState.TempDir()
	cluster := newTestCluster(testState, dataDirectory)
	onlyNode := startTestNode(testState, cluster)
	placement := openTestPlacement(testState, cluster, 2, dataDirectory)
	if addError := placement.Ekle(context.Background(), 7, "hello", testVector()); !errors.Is(addError, ErrYetersizKopya) {
		testState.Fatalf("the ADD returned %v, want ErrYetersizKopya", addError)
	}
	if recordCount := onlyNode.store.Sayi(); recordCount != 0 || placement.Toplam() != 0 {
		testState.Fatalf("the node holds %d records and Toplam is %d, want 0 and 0", recordCount, placement.Toplam())
	}
	startTestNode(testState, cluster)
	if addError := placement.Ekle(context.Background(), 7, "hello", testVector()); addError != nil {
		testState.Fatalf("the ADD with enough nodes returned %v, want nil", addError)
	}
}

// TestEkleGivesUpWhenTooFewNodesConfirm stops one of two nodes with R = 2, so
// only one copy can be made. The ADD must fail without a catalog record; the
// working node keeps its copy, a known and harmless leftover. With a third
// node the same id is then added.
// Author: TASK-3
func TestEkleGivesUpWhenTooFewNodesConfirm(testState *testing.T) {
	dataDirectory := testState.TempDir()
	cluster := newTestCluster(testState, dataDirectory)
	nodes := startTestNodes(testState, cluster, 2)
	placement := openTestPlacement(testState, cluster, 2, dataDirectory)
	nodes[1].stop()
	if addError := placement.Ekle(context.Background(), 7, "hello", testVector()); !errors.Is(addError, ErrYetersizKopya) {
		testState.Fatalf("the ADD returned %v, want ErrYetersizKopya", addError)
	}
	if recordCount := nodes[0].store.Sayi(); recordCount != 1 || placement.Toplam() != 0 {
		testState.Fatalf("the working node holds %d records and Toplam is %d, want 1 and 0", recordCount, placement.Toplam())
	}
	startTestNode(testState, cluster)
	if addError := placement.Ekle(context.Background(), 7, "hello", testVector()); addError != nil {
		testState.Fatalf("the ADD with a third node returned %v, want nil", addError)
	}
}

// TestEkleStopsWhenTooFewCandidatesAreLeft has three nodes and R = 2, and
// stops both map nodes of an id while they are still CANLI. After both fail,
// one candidate is left for two missing copies, so R can no longer be
// reached: the ADD must return ErrYetersizKopya without sending the record
// to the third node.
// Author: TASK-3
func TestEkleStopsWhenTooFewCandidatesAreLeft(testState *testing.T) {
	dataDirectory := testState.TempDir()
	cluster := newTestCluster(testState, dataDirectory)
	nodes := startTestNodes(testState, cluster, 3)
	placement := openTestPlacement(testState, cluster, 2, dataDirectory)
	untouchedNode := nodes[2]
	recordID := idNotPlacedOn(testState, cluster, untouchedNode.nodeID, 2)
	for _, stoppedNode := range nodes[:2] {
		stoppedNode.stop()
		if member, _ := cluster.Uye(stoppedNode.nodeID); !member.Canli {
			testState.Fatal("a stopped node is already OLU; the test needs it CANLI")
		}
	}
	if addError := placement.Ekle(context.Background(), recordID, "hello", testVector()); !errors.Is(addError, ErrYetersizKopya) {
		testState.Fatalf("the ADD returned %v, want ErrYetersizKopya", addError)
	}
	if recordCount := untouchedNode.store.Sayi(); recordCount != 0 || placement.Toplam() != 0 {
		testState.Fatalf("the third node holds %d records and Toplam is %d, want 0 and 0", recordCount, placement.Toplam())
	}
}

// TestEkleGivesUpOnAHangingNodeAfterSaveTimeout puts a record on a node that
// never answers and checks that the ADD waits saveTimeout for it, not
// longer, and then stores the copy on a backup node.
// Author: TASK-3
func TestEkleGivesUpOnAHangingNodeAfterSaveTimeout(testState *testing.T) {
	dataDirectory := testState.TempDir()
	cluster := newTestCluster(testState, dataDirectory)
	startTestNodes(testState, cluster, 2)
	hangingNode := startHangingTestNode(testState, cluster)
	placement := openTestPlacement(testState, cluster, 2, dataDirectory)
	recordID := idPlacedOn(testState, cluster, hangingNode.nodeID, 2)
	startTime := time.Now()
	if addError := placement.Ekle(context.Background(), recordID, "hello", testVector()); addError != nil {
		testState.Fatal(addError)
	}
	if addDuration := time.Since(startTime); addDuration < saveTimeout || addDuration > saveTimeout+2*time.Second {
		testState.Errorf("the ADD took %v, want about %v", addDuration, saveTimeout)
	}
	catalogNodeIDs, found := placement.recordCatalog.lookup(recordID)
	if !found || len(catalogNodeIDs) != 2 || slices.Contains(catalogNodeIDs, hangingNode.nodeID) {
		testState.Fatalf("the catalog has found=%v, nodes %v; want 2 nodes without node %d", found, catalogNodeIDs, hangingNode.nodeID)
	}
}

// storeOnTestNode puts a record straight into the store of one test node,
// without the coordinator, so that a Getir test decides which node holds
// which text.
// Author: TASK-3
// Time: O(1).
// Space: O(t) for a text of t bytes.
// Syscalls: none
func storeOnTestNode(testState *testing.T, node *testNode, id uint64, text string) {
	testState.Helper()
	if saveError := node.store.Kaydet(id, text, testVector()); saveError != nil {
		testState.Fatal(saveError)
	}
}

// commitTestRecord writes the id to the catalog with the given nodes, in
// the given order, as Ekle does after R confirmations. A Getir test uses it
// to choose which copy comes first.
// Author: TASK-3
// Time: O(1).
// Space: O(1).
// Syscalls: pwrite64 and fsync through catalog.commit
func commitTestRecord(testState *testing.T, placement *ShardYerlesim, id uint64, nodes ...*testNode) {
	testState.Helper()
	if reserveError := placement.recordCatalog.reserve(id); reserveError != nil {
		testState.Fatal(reserveError)
	}
	nodeIDs := make([]uint32, 0, len(nodes))
	for _, node := range nodes {
		nodeIDs = append(nodeIDs, node.nodeID)
	}
	if commitError := placement.recordCatalog.commit(id, nodeIDs); commitError != nil {
		testState.Fatal(commitError)
	}
}

// restartTestCluster opens a second Kume on dataDirectory, like a
// coordinator that was restarted: it knows every node from uyeler.txt but
// counts them all as OLU, because the running test nodes send their
// heartbeats to the first Kume. It gets one heartbeat for each node in
// liveNodes, which makes only those CANLI.
// Author: TASK-3
// Time: O(n) for n nodes in uyeler.txt.
// Space: O(n).
// Syscalls: those of YeniKume
func restartTestCluster(testState *testing.T, dataDirectory string, liveNodes ...*testNode) *Kume {
	testState.Helper()
	restartedCluster := newTestCluster(testState, dataDirectory)
	for _, node := range liveNodes {
		_, _ = restartedCluster.KalpAtisi(context.Background(), &kumepb.KalpAtisiIstek{DugumId: node.nodeID})
	}
	return restartedCluster
}

// TestLiveFirst checks the order in which Getir tries the copies: the
// CANLI ones first, then the others, with the catalog order kept inside
// each group. All cases have 5 known nodes.
// Author: TASK-3
func TestLiveFirst(testState *testing.T) {
	testCases := []struct {
		name        string
		copyNodeIDs []uint32
		deadNodeIDs []uint32
		wantedIDs   []uint32
	}{
		{"all live keeps the catalog order", []uint32{4, 2}, nil, []uint32{4, 2}},
		{"an OLU copy goes last", []uint32{2, 4, 1}, []uint32{4}, []uint32{2, 1, 4}},
		{"an unknown node goes last", []uint32{9, 3}, nil, []uint32{3, 9}},
		{"all OLU keeps the catalog order", []uint32{3, 1}, []uint32{1, 3}, []uint32{3, 1}},
	}
	for _, testCase := range testCases {
		testState.Run(testCase.name, func(subtestState *testing.T) {
			orderedIDs := liveFirst(testCase.copyNodeIDs, makeLiveNodeList(5, testCase.deadNodeIDs...))
			if !slices.Equal(orderedIDs, testCase.wantedIDs) {
				subtestState.Errorf("got nodes %v, want %v", orderedIDs, testCase.wantedIDs)
			}
		})
	}
}

// TestGetirReadsTheRecord adds a record with Ekle and reads it back.
// Author: TASK-3
func TestGetirReadsTheRecord(testState *testing.T) {
	dataDirectory := testState.TempDir()
	cluster := newTestCluster(testState, dataDirectory)
	startTestNodes(testState, cluster, 5)
	placement := openTestPlacement(testState, cluster, 2, dataDirectory)
	if addError := placement.Ekle(context.Background(), 42, "hello", testVector()); addError != nil {
		testState.Fatal(addError)
	}
	if text, getError := placement.Getir(context.Background(), 42); getError != nil || text != "hello" {
		testState.Fatalf("Getir returned %q and %v, want \"hello\"", text, getError)
	}
}

// TestGetirRefusesAnIDNotInTheCatalog checks that Getir gives
// ErrBulunamadi for an id that a node holds as a leftover of a failed ADD,
// and for an id whose ADD is still running (only reserved).
// Author: TASK-3
func TestGetirRefusesAnIDNotInTheCatalog(testState *testing.T) {
	const leftoverID, reservedID = 7, 8
	dataDirectory := testState.TempDir()
	cluster := newTestCluster(testState, dataDirectory)
	node := startTestNode(testState, cluster)
	placement := openTestPlacement(testState, cluster, 1, dataDirectory)
	storeOnTestNode(testState, node, leftoverID, "leftover")
	if reserveError := placement.recordCatalog.reserve(reservedID); reserveError != nil {
		testState.Fatal(reserveError)
	}
	for _, id := range []uint64{leftoverID, reservedID} {
		if text, getError := placement.Getir(context.Background(), id); !errors.Is(getError, ErrBulunamadi) {
			testState.Errorf("id %d: Getir returned %q and %v, want ErrBulunamadi", id, text, getError)
		}
	}
}

// TestGetirSkipsAStoppedCopy stops the first copy, which stays CANLI until
// its heartbeats are missed, and checks that the second copy answers.
// Author: TASK-3
func TestGetirSkipsAStoppedCopy(testState *testing.T) {
	dataDirectory := testState.TempDir()
	cluster := newTestCluster(testState, dataDirectory)
	nodes := startTestNodes(testState, cluster, 2)
	placement := openTestPlacement(testState, cluster, 2, dataDirectory)
	for _, node := range nodes {
		storeOnTestNode(testState, node, 7, "hello")
	}
	commitTestRecord(testState, placement, 7, nodes[0], nodes[1])
	nodes[0].stop()
	if member, _ := cluster.Uye(nodes[0].nodeID); !member.Canli {
		testState.Fatal("the stopped node is already OLU; the test needs it CANLI")
	}
	if text, getError := placement.Getir(context.Background(), 7); getError != nil || text != "hello" {
		testState.Fatalf("Getir returned %q and %v, want \"hello\"", text, getError)
	}
}

// TestGetirSkipsACopyThatLostTheRecord gives the first copy an empty store,
// like a memory node after a restart, and checks that its "not found" makes
// Getir ask the second copy.
// Author: TASK-3
func TestGetirSkipsACopyThatLostTheRecord(testState *testing.T) {
	dataDirectory := testState.TempDir()
	cluster := newTestCluster(testState, dataDirectory)
	nodes := startTestNodes(testState, cluster, 2)
	placement := openTestPlacement(testState, cluster, 2, dataDirectory)
	storeOnTestNode(testState, nodes[1], 7, "hello")
	commitTestRecord(testState, placement, 7, nodes[0], nodes[1])
	if text, getError := placement.Getir(context.Background(), 7); getError != nil || text != "hello" {
		testState.Fatalf("Getir returned %q and %v, want \"hello\"", text, getError)
	}
}

// TestGetirGivesUpOnAHangingCopyAfterGetTimeout makes the first copy a node
// that never answers and checks that Getir waits getTimeout for it, not
// longer, and then reads the second copy.
// Author: TASK-3
func TestGetirGivesUpOnAHangingCopyAfterGetTimeout(testState *testing.T) {
	dataDirectory := testState.TempDir()
	cluster := newTestCluster(testState, dataDirectory)
	hangingNode := startHangingTestNode(testState, cluster)
	workingNode := startTestNode(testState, cluster)
	placement := openTestPlacement(testState, cluster, 2, dataDirectory)
	storeOnTestNode(testState, workingNode, 7, "hello")
	commitTestRecord(testState, placement, 7, hangingNode, workingNode)
	startTime := time.Now()
	if text, getError := placement.Getir(context.Background(), 7); getError != nil || text != "hello" {
		testState.Fatalf("Getir returned %q and %v, want \"hello\"", text, getError)
	}
	if getDuration := time.Since(startTime); getDuration < getTimeout || getDuration > getTimeout+time.Second {
		testState.Errorf("the GET took %v, want about %v", getDuration, getTimeout)
	}
}

// TestGetirTriesLiveCopiesFirst lists an OLU node before a CANLI node in the
// catalog and gives each its own text, so the answer shows which copy was
// read: it must be the CANLI one.
// Author: TASK-3
func TestGetirTriesLiveCopiesFirst(testState *testing.T) {
	dataDirectory := testState.TempDir()
	nodes := startTestNodes(testState, newTestCluster(testState, dataDirectory), 2)
	oluNode, liveNode := nodes[0], nodes[1]
	placement := openTestPlacement(testState, restartTestCluster(testState, dataDirectory, liveNode), 2, dataDirectory)
	storeOnTestNode(testState, oluNode, 7, "from the OLU node")
	storeOnTestNode(testState, liveNode, 7, "from the CANLI node")
	commitTestRecord(testState, placement, 7, oluNode, liveNode)
	if text, getError := placement.Getir(context.Background(), 7); getError != nil || text != "from the CANLI node" {
		testState.Fatalf("Getir returned %q and %v, want the text of the CANLI node", text, getError)
	}
}

// TestGetirReadsAnOLUCopy restarts the coordinator's cluster, so every node
// is OLU although it runs, as in the first seconds after a restart (T4),
// and checks that Getir still reads the record.
// Author: TASK-3
func TestGetirReadsAnOLUCopy(testState *testing.T) {
	dataDirectory := testState.TempDir()
	nodes := startTestNodes(testState, newTestCluster(testState, dataDirectory), 2)
	restartedCluster := restartTestCluster(testState, dataDirectory)
	if liveCount := len(restartedCluster.CanliUyeler()); liveCount != 0 {
		testState.Fatalf("%d nodes are live right after the restart, want 0", liveCount)
	}
	placement := openTestPlacement(testState, restartedCluster, 2, dataDirectory)
	for _, node := range nodes {
		storeOnTestNode(testState, node, 7, "hello")
	}
	commitTestRecord(testState, placement, 7, nodes[0], nodes[1])
	if text, getError := placement.Getir(context.Background(), 7); getError != nil || text != "hello" {
		testState.Fatalf("Getir returned %q and %v, want \"hello\"", text, getError)
	}
}

// TestGetirFailsWhenNoCopyAnswers stops both copies and checks that Getir
// gives ErrErisilemez.
// Author: TASK-3
func TestGetirFailsWhenNoCopyAnswers(testState *testing.T) {
	dataDirectory := testState.TempDir()
	cluster := newTestCluster(testState, dataDirectory)
	nodes := startTestNodes(testState, cluster, 2)
	placement := openTestPlacement(testState, cluster, 2, dataDirectory)
	for _, node := range nodes {
		storeOnTestNode(testState, node, 7, "hello")
	}
	commitTestRecord(testState, placement, 7, nodes[0], nodes[1])
	for _, node := range nodes {
		node.stop()
	}
	if text, getError := placement.Getir(context.Background(), 7); !errors.Is(getError, ErrErisilemez) {
		testState.Fatalf("Getir returned %q and %v, want ErrErisilemez", text, getError)
	}
}

// TestGetirFailsWhenEveryCopyLostTheRecord gives both copies an empty
// store: they answer "not found", but the catalog has the id, so Getir must
// give ErrErisilemez, not ErrBulunamadi.
// Author: TASK-3
func TestGetirFailsWhenEveryCopyLostTheRecord(testState *testing.T) {
	dataDirectory := testState.TempDir()
	cluster := newTestCluster(testState, dataDirectory)
	nodes := startTestNodes(testState, cluster, 2)
	placement := openTestPlacement(testState, cluster, 2, dataDirectory)
	commitTestRecord(testState, placement, 7, nodes[0], nodes[1])
	if text, getError := placement.Getir(context.Background(), 7); !errors.Is(getError, ErrErisilemez) {
		testState.Fatalf("Getir returned %q and %v, want ErrErisilemez", text, getError)
	}
}

// scoredVector returns a vector whose score against askVector is score: the
// first number is score and the others are 0. A Sor test uses it to decide
// the order of the results.
// Author: TASK-3
// Time: O(1); always 1536 bytes.
// Space: O(1).
// Syscalls: none
func scoredVector(score float32) []byte {
	vector := make([]float32, vektor.Boyut)
	vector[0] = score
	return vektor.Kodla(vector)
}

// askVector returns the question vector of the Sor tests: the first number
// is 1 and the others are 0, so a record's score is the first number of its
// vector.
// Author: TASK-3
// Time: O(1); always 1536 bytes.
// Space: O(1).
// Syscalls: none
func askVector() []byte {
	return scoredVector(1)
}

// storeScoredOnTestNode puts a record with the text "hello" and the given
// score straight into the store of one test node, without the coordinator
// and without the catalog, like a leftover of a failed ADD.
// Author: TASK-3
// Time: O(1).
// Space: O(1).
// Syscalls: none
func storeScoredOnTestNode(testState *testing.T, node *testNode, id uint64, score float32) {
	testState.Helper()
	if saveError := node.store.Kaydet(id, "hello", scoredVector(score)); saveError != nil {
		testState.Fatal(saveError)
	}
}

// addScoredTestRecord puts a record with the given score on every node of
// the list and writes it to the catalog with those nodes, as a finished ADD
// leaves it.
// Author: TASK-3
// Time: O(c) for c nodes.
// Space: O(c).
// Syscalls: pwrite64 and fsync through catalog.commit
func addScoredTestRecord(testState *testing.T, placement *ShardYerlesim, id uint64, score float32, nodes ...*testNode) {
	testState.Helper()
	for _, node := range nodes {
		storeScoredOnTestNode(testState, node, id, score)
	}
	commitTestRecord(testState, placement, id, nodes...)
}

// checkSorAnswer runs Sor and checks its answer: the ids of the results in
// order, each with the text "hello", the number of nodes that answered, the
// number of nodes asked, and no error.
// Author: TASK-3
// Time: O(r) for r results, plus the time of Sor.
// Space: O(r).
// Syscalls: none of its own; those of Sor
func checkSorAnswer(testState *testing.T, placement *ShardYerlesim, resultCount int, wantedIDs []uint64, wantedAnswered, wantedAsked int) {
	testState.Helper()
	results, answeredCount, askedCount, askError := placement.Sor(context.Background(), askVector(), resultCount)
	if askError != nil {
		testState.Fatalf("Sor returned the error %v, want nil", askError)
	}
	resultIDs := make([]uint64, 0, len(results))
	for _, result := range results {
		resultIDs = append(resultIDs, result.ID)
		if result.Metin != "hello" {
			testState.Errorf("id %d has the text %q, want \"hello\"", result.ID, result.Metin)
		}
	}
	if !slices.Equal(resultIDs, wantedIDs) {
		testState.Errorf("got ids %v, want %v", resultIDs, wantedIDs)
	}
	if answeredCount != wantedAnswered || askedCount != wantedAsked {
		testState.Errorf("got %d/%d nodes, want %d/%d", answeredCount, askedCount, wantedAnswered, wantedAsked)
	}
}

// TestNodeResultCount checks that each node is asked for twice the results
// of the client, but never for more than a node accepts.
// Author: TASK-3
func TestNodeResultCount(testState *testing.T) {
	testCases := []struct {
		resultCount int
		wantedCount uint32
	}{
		{1, 2},
		{10, 20},
		{49, 98},
		{50, 100},
		{100, 100},
	}
	for _, testCase := range testCases {
		if nodeCount := nodeResultCount(testCase.resultCount); nodeCount != testCase.wantedCount {
			testState.Errorf("nodeResultCount(%d) = %d, want %d", testCase.resultCount, nodeCount, testCase.wantedCount)
		}
	}
}

// TestSorReturnsTheBestResultsOfAllNodes spreads six records over three
// nodes and checks that the best four come back in score order, whichever
// node holds them.
// Author: TASK-3
func TestSorReturnsTheBestResultsOfAllNodes(testState *testing.T) {
	dataDirectory := testState.TempDir()
	cluster := newTestCluster(testState, dataDirectory)
	nodes := startTestNodes(testState, cluster, 3)
	placement := openTestPlacement(testState, cluster, 1, dataDirectory)
	addScoredTestRecord(testState, placement, 1, 0.9, nodes[0])
	addScoredTestRecord(testState, placement, 2, 0.8, nodes[1])
	addScoredTestRecord(testState, placement, 3, 0.7, nodes[2])
	addScoredTestRecord(testState, placement, 4, 0.6, nodes[0])
	addScoredTestRecord(testState, placement, 5, 0.5, nodes[1])
	addScoredTestRecord(testState, placement, 6, 0.4, nodes[2])
	checkSorAnswer(testState, placement, 4, []uint64{1, 2, 3, 4}, 3, 3)
}

// TestSorCountsACopiedRecordOnce puts one record on two nodes, as R = 2
// does, and checks that it appears once.
// Author: TASK-3
func TestSorCountsACopiedRecordOnce(testState *testing.T) {
	dataDirectory := testState.TempDir()
	cluster := newTestCluster(testState, dataDirectory)
	nodes := startTestNodes(testState, cluster, 2)
	placement := openTestPlacement(testState, cluster, 2, dataDirectory)
	addScoredTestRecord(testState, placement, 7, 0.9, nodes[0], nodes[1])
	addScoredTestRecord(testState, placement, 8, 0.5, nodes[0], nodes[1])
	checkSorAnswer(testState, placement, 10, []uint64{7, 8}, 2, 2)
}

// TestSorDropsIDsNotInTheCatalog gives a node a leftover of a failed ADD and
// a record whose ADD is still running (only reserved), both with a better
// score than the one record in the catalog, and checks that only that one
// comes back (6.3).
// Author: TASK-3
func TestSorDropsIDsNotInTheCatalog(testState *testing.T) {
	const leftoverID, reservedID, storedID = 7, 8, 9
	dataDirectory := testState.TempDir()
	cluster := newTestCluster(testState, dataDirectory)
	node := startTestNode(testState, cluster)
	placement := openTestPlacement(testState, cluster, 1, dataDirectory)
	storeScoredOnTestNode(testState, node, leftoverID, 0.9)
	storeScoredOnTestNode(testState, node, reservedID, 0.8)
	if reserveError := placement.recordCatalog.reserve(reservedID); reserveError != nil {
		testState.Fatal(reserveError)
	}
	addScoredTestRecord(testState, placement, storedID, 0.5, node)
	checkSorAnswer(testState, placement, 10, []uint64{storedID}, 1, 1)
}

// TestSorLeavesRoomForLeftovers gives a node two leftovers that are its
// best records. Asked for only k = 2 results, the node would send just the
// two leftovers and the answer would be empty; asked for 2k it still sends
// two records of the catalog.
// Author: TASK-3
func TestSorLeavesRoomForLeftovers(testState *testing.T) {
	dataDirectory := testState.TempDir()
	cluster := newTestCluster(testState, dataDirectory)
	node := startTestNode(testState, cluster)
	placement := openTestPlacement(testState, cluster, 1, dataDirectory)
	storeScoredOnTestNode(testState, node, 101, 0.9)
	storeScoredOnTestNode(testState, node, 102, 0.8)
	addScoredTestRecord(testState, placement, 1, 0.5, node)
	addScoredTestRecord(testState, placement, 2, 0.4, node)
	addScoredTestRecord(testState, placement, 3, 0.3, node)
	checkSorAnswer(testState, placement, 2, []uint64{1, 2}, 1, 1)
}

// TestSorSkipsAStoppedNode stops one of three nodes, which stays CANLI until
// its heartbeats are missed, and checks that it is asked but counted as not
// answering, and that the other two still give their results.
// Author: TASK-3
func TestSorSkipsAStoppedNode(testState *testing.T) {
	dataDirectory := testState.TempDir()
	cluster := newTestCluster(testState, dataDirectory)
	nodes := startTestNodes(testState, cluster, 3)
	placement := openTestPlacement(testState, cluster, 1, dataDirectory)
	addScoredTestRecord(testState, placement, 1, 0.9, nodes[0])
	addScoredTestRecord(testState, placement, 2, 0.8, nodes[1])
	addScoredTestRecord(testState, placement, 3, 0.7, nodes[2])
	nodes[0].stop()
	if member, _ := cluster.Uye(nodes[0].nodeID); !member.Canli {
		testState.Fatal("the stopped node is already OLU; the test needs it CANLI")
	}
	checkSorAnswer(testState, placement, 10, []uint64{2, 3}, 2, 3)
}

// TestSorGivesUpOnAHangingNodeAfterAskTimeout adds a node that never answers
// and checks that the ASK waits askTimeout for it, not longer, and still
// returns the results of the working node.
// Author: TASK-3
func TestSorGivesUpOnAHangingNodeAfterAskTimeout(testState *testing.T) {
	dataDirectory := testState.TempDir()
	cluster := newTestCluster(testState, dataDirectory)
	workingNode := startTestNode(testState, cluster)
	startHangingTestNode(testState, cluster)
	placement := openTestPlacement(testState, cluster, 1, dataDirectory)
	addScoredTestRecord(testState, placement, 1, 0.9, workingNode)
	startTime := time.Now()
	checkSorAnswer(testState, placement, 10, []uint64{1}, 1, 2)
	if askDuration := time.Since(startTime); askDuration < askTimeout || askDuration > askTimeout+time.Second {
		testState.Errorf("the ASK took %v, want about %v", askDuration, askTimeout)
	}
}

// TestSorAsksOnlyLiveNodes restarts the coordinator's cluster with a
// heartbeat from only one of two nodes, so the other is OLU although it
// runs, and checks that only the CANLI node is asked.
// Author: TASK-3
func TestSorAsksOnlyLiveNodes(testState *testing.T) {
	dataDirectory := testState.TempDir()
	nodes := startTestNodes(testState, newTestCluster(testState, dataDirectory), 2)
	oluNode, liveNode := nodes[0], nodes[1]
	placement := openTestPlacement(testState, restartTestCluster(testState, dataDirectory, liveNode), 1, dataDirectory)
	addScoredTestRecord(testState, placement, 1, 0.9, oluNode)
	addScoredTestRecord(testState, placement, 2, 0.8, liveNode)
	checkSorAnswer(testState, placement, 10, []uint64{2}, 1, 1)
}

// TestSorAsksNobodyWithNoLiveNode restarts the coordinator's cluster, so
// every node is OLU, as in the first seconds after a restart, and checks
// that the answer is empty, "0/0", without an error.
// Author: TASK-3
func TestSorAsksNobodyWithNoLiveNode(testState *testing.T) {
	dataDirectory := testState.TempDir()
	nodes := startTestNodes(testState, newTestCluster(testState, dataDirectory), 2)
	placement := openTestPlacement(testState, restartTestCluster(testState, dataDirectory), 1, dataDirectory)
	addScoredTestRecord(testState, placement, 1, 0.9, nodes[0])
	checkSorAnswer(testState, placement, 10, []uint64{}, 0, 0)
}

// TestSorAnswersEmptyWhenNoNodeAnswers stops both nodes while they are still
// CANLI and checks that the answer is empty, "0/2", without an error.
// Author: TASK-3
func TestSorAnswersEmptyWhenNoNodeAnswers(testState *testing.T) {
	dataDirectory := testState.TempDir()
	cluster := newTestCluster(testState, dataDirectory)
	nodes := startTestNodes(testState, cluster, 2)
	placement := openTestPlacement(testState, cluster, 1, dataDirectory)
	addScoredTestRecord(testState, placement, 1, 0.9, nodes[0])
	for _, node := range nodes {
		node.stop()
	}
	checkSorAnswer(testState, placement, 10, []uint64{}, 0, 2)
}

// TestSorGivesTheSameAnswerAfterANodeStops is a small T2: it adds 30 records
// with Ekle to 5 nodes with R = 2, asks for the best 10, stops one node and
// asks again. Every record of the stopped node has a second copy, so the
// ids must be the same, with one node fewer answering.
// Author: TASK-3
func TestSorGivesTheSameAnswerAfterANodeStops(testState *testing.T) {
	dataDirectory := testState.TempDir()
	cluster := newTestCluster(testState, dataDirectory)
	nodes := startTestNodes(testState, cluster, 5)
	placement := openTestPlacement(testState, cluster, 2, dataDirectory)
	for id := range uint64(30) {
		if addError := placement.Ekle(context.Background(), id, "hello", scoredVector(float32(id)/100)); addError != nil {
			testState.Fatal(addError)
		}
	}
	bestIDs := []uint64{29, 28, 27, 26, 25, 24, 23, 22, 21, 20}
	checkSorAnswer(testState, placement, 10, bestIDs, 5, 5)
	nodes[0].stop()
	checkSorAnswer(testState, placement, 10, bestIDs, 4, 5)
}
