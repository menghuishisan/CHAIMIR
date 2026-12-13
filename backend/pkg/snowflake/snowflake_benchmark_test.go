// snowflake_benchmark_test 测量主键 ID 生成的串行和并行吞吐。
package snowflake

import (
	"sync"
	"testing"
)

func TestGenerateConcurrentUniqueIDs(t *testing.T) {
	const workers, perWorker = 32, 1024
	nodes := make([]*Node, 2)
	for i := range nodes {
		var err error
		nodes[i], err = NewNode(int64(i))
		if err != nil {
			t.Fatal(err)
		}
	}
	ids := make(chan int64, workers*perWorker)
	var workersDone sync.WaitGroup
	for worker := range workers {
		workersDone.Go(func() {
			node := nodes[worker%len(nodes)]
			for range perWorker {
				ids <- node.Generate()
			}
		})
	}
	workersDone.Wait()
	close(ids)
	seen := make(map[int64]bool, workers*perWorker)
	for id := range ids {
		if id <= 0 || seen[id] {
			t.Fatalf("invalid or duplicate ID: %d", id)
		}
		seen[id] = true
	}
	for _, node := range nodes {
		previous := node.Generate()
		for range 8192 {
			next := node.Generate()
			if next <= previous {
				t.Fatalf("ID did not advance: %d -> %d", previous, next)
			}
			previous = next
		}
	}
}

func TestRejectInvalidNodeID(t *testing.T) {
	for _, id := range []int64{-1, 1024} {
		if _, err := NewNode(id); err == nil {
			t.Fatalf("accepted node ID %d", id)
		}
	}
}

// BenchmarkGenerate 测量单 goroutine 生成 ID 的成本。
func BenchmarkGenerate(b *testing.B) {
	node, err := NewNode(1)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = node.Generate()
	}
}

// BenchmarkGenerateParallel 测量并发请求下互斥锁和时钟逻辑的吞吐。
func BenchmarkGenerateParallel(b *testing.B) {
	node, err := NewNode(1)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			_ = node.Generate()
		}
	})
}
