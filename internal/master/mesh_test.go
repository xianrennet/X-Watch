package master

import (
	"testing"

	"x-watch/internal/common"
)

func TestMeshTaskName(t *testing.T) {
	cases := []struct {
		nameA, nameB, ipVer, want string
	}{
		{"西安宽带移动", "宝鸡宽带移动", "", "互拨 西安宽带移动→宝鸡宽带移动"},
		{"西安宽带移动", "宝鸡宽带移动", "auto", "互拨 西安宽带移动→宝鸡宽带移动"},
		{"西安宽带移动", "宝鸡宽带移动", common.IPVersionIPv4, "互拨 西安宽带移动→宝鸡宽带移动"},
		{"西安宽带移动", "宝鸡宽带移动", common.IPVersionIPv6, "互拨 西安宽带移动→宝鸡宽带移动 v6"},
		{"A", "B", "v6", "互拨 A→B v6"}, // 兼容别名写法
	}
	for _, c := range cases {
		if got := meshTaskName(c.nameA, c.nameB, c.ipVer); got != c.want {
			t.Errorf("meshTaskName(%q,%q,%q)=%q, want %q", c.nameA, c.nameB, c.ipVer, got, c.want)
		}
	}
}

// v4 与 v6 互拨任务名必须不同，否则 handleMesh 按名称去重时会互相覆盖。
func TestMeshTaskNameV4V6NoCollide(t *testing.T) {
	v4 := meshTaskName("A", "B", common.IPVersionIPv4)
	v6 := meshTaskName("A", "B", common.IPVersionIPv6)
	if v4 == v6 {
		t.Fatalf("v4 与 v6 互拨任务名相同会互相覆盖: %q", v4)
	}
}
