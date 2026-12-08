//go:build windows

package agent

// Windows 版本识别回归测试。重点覆盖「Win11 被识别成 Win10」：
// 注册表 ProductName 在 Win11 上仍是 "Windows 10 xxx"，必须按 Build 号纠正。

import "testing"

// TestCorrectWindowsProduct 验证按 Build 号纠正产品名的各种组合。
func TestCorrectWindowsProduct(t *testing.T) {
	cases := []struct {
		name     string
		product  string
		build    string
		instType string
		want     string
	}{
		{"Win11 22H2 专业版", "Windows 10 Pro", "22621", "Client", "Windows 11 Pro"},
		{"Win11 23H2 家庭版", "Windows 10 Home", "22631", "Client", "Windows 11 Home"},
		{"Win11 24H2 企业版", "Windows 10 Enterprise", "26100", "Client", "Windows 11 Enterprise"},
		{"Win11 25H2", "Windows 10 Pro", "26200", "Client", "Windows 11 Pro"},
		{"Win11 家庭中文版", "Windows 10 Home China", "22631", "Client", "Windows 11 Home China"},
		{"Win10 22H2 不应改", "Windows 10 Pro", "19045", "Client", "Windows 10 Pro"},
		{"Win10 21H2 不应改", "Windows 10 Pro", "19044", "Client", "Windows 10 Pro"},
		{"Server 2022 不应改", "Windows Server 2022 Datacenter", "20348", "Server", "Windows Server 2022 Datacenter"},
		{"Server 2025 不应改", "Windows Server 2025 Standard", "26100", "Server", "Windows Server 2025 Standard"},
		{"Server 内核但 ProductName 含 10", "Windows 10 Server", "22621", "Server", "Windows 10 Server"},
		{"已是 Win11 保持不变", "Windows 11 Pro", "22631", "Client", "Windows 11 Pro"},
		{"空产品名不处理", "", "22631", "Client", ""},
	}
	for _, c := range cases {
		if got := correctWindowsProduct(c.product, c.build, c.instType); got != c.want {
			t.Errorf("%s: correctWindowsProduct(%q, %q, %q) = %q，期望 %q",
				c.name, c.product, c.build, c.instType, got, c.want)
		}
	}
}

// TestWindowsNameFromBuild 验证 ProductName 缺失时的兜底推断。
func TestWindowsNameFromBuild(t *testing.T) {
	cases := []struct {
		build    string
		instType string
		want     string
	}{
		{"26200", "Client", "Windows 11 25H2"},
		{"26100", "Client", "Windows 11 24H2"},
		{"26100", "Server", "Windows Server 2025"},
		{"22631", "Client", "Windows 11 23H2"},
		{"22621", "Client", "Windows 11 22H2"},
		{"22000", "Client", "Windows 11 21H2"},
		{"19045", "Client", "Windows 10 22H2"},
		{"19045", "Server", "Windows Server 2019"},
		{"20348", "Server", "Windows Server 2022"},
		{"17763", "Client", "Windows 10 1809"},
	}
	for _, c := range cases {
		if got := windowsNameFromBuild(c.build, c.instType); got != c.want {
			t.Errorf("windowsNameFromBuild(%q, %q) = %q，期望 %q", c.build, c.instType, got, c.want)
		}
	}
}

// TestWindowsEditionCN 验证常见 EditionID 的中文映射（含 Win11 新增的工作站版/S 模式）。
func TestWindowsEditionCN(t *testing.T) {
	cases := map[string]string{
		"Professional":            "专业版",
		"Core":                    "家庭版",
		"CoreCountrySpecific":     "家庭中文版",
		"CoreSingleLanguage":      "家庭单语言版",
		"ProfessionalWorkstation": "专业工作站版",
		"EnterpriseS":             "企业版 LTSC",
		"IoTEnterprise":           "IoT 企业版",
		"CloudEdition":            "家庭版 S 模式",
		"ServerDatacenter":        "数据中心版",
		"Education":               "教育版",
	}
	for in, want := range cases {
		if got := windowsEditionCN(in); got != want {
			t.Errorf("windowsEditionCN(%q) = %q，期望 %q", in, got, want)
		}
	}
}
