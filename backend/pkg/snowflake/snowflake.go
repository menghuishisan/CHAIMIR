// Package snowflake 生成可存入 BIGINT 的分布式 ID。
package snowflake

import (
	"github.com/bwmarrin/snowflake"
)

// Node 是并发安全的雪花 ID 生成器。
type Node struct {
	node *snowflake.Node
}

// Generator 是平台统一 ID 生成契约;业务模块只依赖该契约。
type Generator interface {
	Generate() int64
}

// NewNode 创建指定节点编号的生成器;越界返回错误。
func NewNode(nodeID int64) (*Node, error) {
	node, err := snowflake.NewNode(nodeID)
	if err != nil {
		return nil, err
	}
	return &Node{node: node}, nil
}

// Generate 在同一节点内单调分配 ID。部署时为各节点配置唯一编号。
func (n *Node) Generate() int64 {
	return n.node.Generate().Int64()
}
