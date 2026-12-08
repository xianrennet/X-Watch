package agent

import (
	"os"
	"path/filepath"
	"testing"

	"x-watch/internal/common"
)

// TestResetIDPrevIDChain 回归：重置节点 ID 的旧 ID 携带逻辑。
//  1. 单次重置：prevID 记录旧 ID；
//  2. 连续两次重置（同一批指令一次下发、中间无心跳）：保留最早的旧 ID，
//     主控按「最早旧 ID → 当前 ID」一次迁移即可（中间 ID 从未注册过）；
//  3. 心跳确认后仅当 prevID 未变化才清除，防止误清在途期间刚写入的新旧 ID 对。
func TestResetIDPrevIDChain(t *testing.T) {
	idFile := filepath.Join(t.TempDir(), "agent.id")
	id1 := newAgentID()
	a := &Agent{cfg: Config{IDFile: idFile}, id: id1, workers: map[string]*worker{}}
	reset := func() common.Command { return common.Command{ID: "cmd", Type: "reset_id"} }

	// 第一次重置：ID1 -> ID2，prevID = ID1
	a.handleCommand(reset())
	id2 := a.curID()
	if id2 == id1 {
		t.Fatalf("重置后应生成新 ID，实际仍为 %s", id2)
	}
	if got := a.takePrevID(); got != id1 {
		t.Fatalf("prevID 应为最早旧 ID %s，实际 %q", id1, got)
	}

	// 第二次重置（心跳尚未发出）：ID2 -> ID3，prevID 仍保留 ID1
	a.handleCommand(reset())
	id3 := a.curID()
	if id3 == id2 {
		t.Fatalf("第二次重置应生成新 ID，实际仍为 %s", id3)
	}
	if got := a.takePrevID(); got != id1 {
		t.Fatalf("连续重置应保留最早旧 ID %s，实际 %q", id1, got)
	}

	// 心跳确认：携带的 prevID 与当前一致，清除成功
	a.clearPrevIDIf(a.takePrevID())
	if got := a.takePrevID(); got != "" {
		t.Fatalf("心跳确认后 prevID 应清空，实际 %q", got)
	}

	// 在途保护：第三次重置写入 prevID=ID3 后，模拟「携带空 prevID 的旧心跳」
	// 返回 200 触发 clearPrevIDIf("")，不得清掉刚记录的旧 ID
	a.handleCommand(reset())
	id4 := a.curID()
	if got := a.takePrevID(); got != id3 {
		t.Fatalf("第三次重置后 prevID 应为 %s，实际 %q", id3, got)
	}
	a.clearPrevIDIf("")
	if got := a.takePrevID(); got != id3 {
		t.Fatalf("在途心跳确认不应清掉新写入的 prevID %s，实际 %q", id3, got)
	}
	if id4 == id3 {
		t.Fatal("第三次重置应生成新 ID")
	}

	// ID 文件应与当前 ID 一致（落盘即生效，重启后仍用新 ID）
	b, err := os.ReadFile(idFile)
	if err != nil || string(b) != id4 {
		t.Fatalf("ID 文件应为 %s（err=%v），实际 %q", id4, err, string(b))
	}
}
