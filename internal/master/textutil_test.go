package master

import (
	"testing"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
)

func TestToUTF8(t *testing.T) {
	// 已是 UTF-8：原样返回
	if got := toUTF8("上海节点-域名"); got != "上海节点-域名" {
		t.Fatalf("utf8 passthrough failed: %q", got)
	}
	// ASCII 不受影响
	if got := toUTF8("node-a"); got != "node-a" {
		t.Fatalf("ascii passthrough failed: %q", got)
	}
	// GBK 字节流：转成 UTF-8
	gbk, err := simplifiedchinese.GBK.NewEncoder().String("西安监测节点2")
	if err != nil {
		t.Fatal(err)
	}
	got := toUTF8(gbk)
	if got != "西安监测节点2" {
		t.Fatalf("gbk decode failed: %q", got)
	}
	if !utf8.ValidString(got) {
		t.Fatal("result is not valid utf8")
	}
}
