package agent

import (
	"testing"

	"x-watch/internal/common"
)

// 全局默认（Ping 快连包数 / 丢包阈值）变化必须热更新到已运行的 worker：
// 主控每次 poll 下发最新有效值，若 worker 沿用创建时的旧值，
// 「监控设置」里修改这两项对已在跑的任务不生效（需重启 Agent 才生效）。
func TestReconcileHotUpdatesGlobalDefaults(t *testing.T) {
	a := &Agent{workers: map[string]*worker{}, resultCh: make(chan common.ProbeResult, 8)}
	base := common.TaskAssignment{
		Task:           common.Task{ID: "t1", Name: "测试", Type: "tcp", Target: "127.0.0.1", Port: 1, IntervalSec: 3600, LossThreshold: 100},
		ResolvedTarget: "127.0.0.1",
		PingCount:      10,
	}
	a.reconcile([]common.TaskAssignment{base})
	w := a.workers["t1"]
	if w == nil {
		t.Fatal("worker 未启动")
	}
	// 仅全局默认变化：快连包数 10→100、丢包阈值 100→50（任务本体不变，不应重建 worker）
	next := base
	next.PingCount = 100
	next.Task.LossThreshold = 50
	a.reconcile([]common.TaskAssignment{next})
	if a.workers["t1"] != w {
		t.Fatal("仅全局默认变化不应重建 worker")
	}
	if w.task.PingCount != 100 {
		t.Fatalf("PingCount 未热更新：want 100, got %d", w.task.PingCount)
	}
	if w.task.LossThreshold != 50 {
		t.Fatalf("LossThreshold 未热更新：want 50, got %d", w.task.LossThreshold)
	}
	// 目标地址变化仍走重建路径：新 worker 的 ResolvedTarget 应为新地址
	next2 := base
	next2.ResolvedTarget = "127.0.0.2"
	a.reconcile([]common.TaskAssignment{next2})
	w2 := a.workers["t1"]
	if w2 == nil || w2 == w {
		t.Fatal("目标地址变化应重建 worker")
	}
	if w2.task.ResolvedTarget != "127.0.0.2" {
		t.Fatalf("重建后 ResolvedTarget 应为新地址：got %s", w2.task.ResolvedTarget)
	}
}
