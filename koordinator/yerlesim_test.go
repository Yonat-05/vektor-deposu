// File: koordinator/yerlesim_test.go
// Author: TASK-3
// Purpose: Tests for ShardYerlesim: the id to shard and shard to node
//   functions, the balance over 10,000 ids, the constructor, and restarting
//   the coordinator. It also holds the helper that starts storage nodes
//   inside the test process; they speak real gRPC on a local port and keep
//   their records in memory.
// Imports:
//   - context: Background for the calls to the cluster and the nodes
//   - net: Listen on a free local port for each node
//   - slices: Equal to compare lists of node ids
//   - sync: OnceFunc so that a node can be stopped twice safely
//   - testing: T for the tests
//   - time: NewTicker for the heartbeats
//   - google.golang.org/grpc: NewServer for the nodes
//   - vektordeposu/dugum: Sunucu and BellekDepo, the node under the gRPC server
//   - vektordeposu/kumepb: the gRPC messages and RegisterDugumServer
//   - vektordeposu/vektor: Bayt, the size of a vector
// Exports:
//   - none

package koordinator

import (
	"context"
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

// startTestNode starts one storage node, adds it to the cluster and
// registers the cleanup that stops it.
// Author: TASK-3
// Time: O(1).
// Space: O(1).
// Syscalls: socket, bind, listen and those of Kume.UyeOl
func startTestNode(testState *testing.T, cluster *Kume) *testNode {
	testState.Helper()
	listener, listenError := net.Listen("tcp", "127.0.0.1:0")
	if listenError != nil {
		testState.Fatal(listenError)
	}
	store := dugum.YeniBellekDepo()
	server := grpc.NewServer()
	kumepb.RegisterDugumServer(server, &dugum.Sunucu{Depo: store})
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
