package master

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 新生成的配置文件头必须是 X-Watch，不能残留旧产品名。
func TestNewConfigHeaderBrand(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ConfigFileName)
	c, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("创建配置失败: %v", err)
	}
	raw, err := os.ReadFile(c.Path())
	if err != nil {
		t.Fatal(err)
	}
	head := strings.SplitN(string(raw), "\n", 2)[0]
	if !strings.Contains(head, "X-Watch 主控配置文件") {
		t.Fatalf("注释头不符: %q", head)
	}
	if strings.Contains(strings.ToLower(string(raw)), "sentry") {
		t.Fatalf("配置里残留旧产品名:\n%s", raw)
	}
}

// 初始密码必须与发布文档一致。
func TestDefaultAdminPassword(t *testing.T) {
	if DefaultAdminPass != "x-watch123" {
		t.Fatalf("初始密码不符: %q", DefaultAdminPass)
	}
}

// 旧配置的注释头带着 X-Sentry：启动后就地改写，键值（含密文口令）保持不变。
func TestNormalizeConfigBrandOnLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ConfigFileName)
	enc := encryptSecret(DefaultAdminPass)
	legacy := "# X-Sentry 主控配置文件（修改后重启主控生效）\n" +
		"# 管理员密码会以 ENC[...] 密文回写；直接填明文也可以，启动时自动加密。\n" +
		"listen: \":18080\"\n" +
		"data_dir: \"data\"\n" +
		"admin_user: \"admin\"\n" +
		"admin_password: \"" + enc + "\"\n"
	if err := os.WriteFile(path, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("读取旧配置失败: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	if strings.Contains(got, "X-Sentry") {
		t.Fatalf("旧产品名未清理:\n%s", got)
	}
	if !strings.Contains(got, "# X-Watch 主控配置文件（修改后重启主控生效）") {
		t.Fatalf("注释头未改写:\n%s", got)
	}
	if !strings.Contains(got, `admin_password: "`+enc+`"`) {
		t.Fatalf("键值被改坏:\n%s", got)
	}
	if c.Listen != ":18080" || c.AdminUser != "admin" {
		t.Fatalf("配置加载异常: %+v", c)
	}
}

// 旧版 x-sentry.yaml 自动迁移为 x-watch.yaml，旧文件保留。
func TestMigrateLegacyYAMLConfig(t *testing.T) {
	dir := t.TempDir()
	oldPath := filepath.Join(dir, LegacyYAMLConfigFileName)
	body := "# X-Sentry 主控配置文件（修改后重启主控生效）\n" +
		"listen: \":19000\"\n" +
		"data_dir: \"data\"\n" +
		"admin_user: \"ops\"\n" +
		"admin_password: \"" + encryptSecret(DefaultAdminPass) + "\"\n"
	if err := os.WriteFile(oldPath, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := LoadConfig(filepath.Join(dir, ConfigFileName))
	if err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	if c.Listen != ":19000" || c.AdminUser != "ops" {
		t.Fatalf("迁移后配置内容不对: %+v", c)
	}
	migrated, err := os.ReadFile(filepath.Join(dir, ConfigFileName))
	if err != nil {
		t.Fatalf("迁移后的文件不存在: %v", err)
	}
	if strings.Contains(string(migrated), "X-Sentry") || strings.Contains(string(migrated), "x-sentry") {
		t.Fatalf("迁移后仍含旧产品名:\n%s", migrated)
	}
	if _, err := os.Stat(oldPath); err != nil {
		t.Fatalf("旧配置文件应保留作备份: %v", err)
	}
}

// 键值行里出现旧字样时不能被误改（只动注释行）。
func TestNormalizeConfigBrandKeepsValues(t *testing.T) {
	in := "# X-Sentry 主控配置文件\nlisten: \":18080\"\ndata_dir: \"x-sentry-dir\"\n"
	out, changed := normalizeConfigBrand([]byte(in))
	if !changed {
		t.Fatal("应识别到需要改写")
	}
	got := string(out)
	if !strings.Contains(got, "# X-Watch 主控配置文件") {
		t.Fatalf("注释未改写: %q", got)
	}
	if !strings.Contains(got, `data_dir: "x-sentry-dir"`) {
		t.Fatalf("键值被误改: %q", got)
	}
	if _, again := normalizeConfigBrand(out); again {
		t.Fatal("重复调用应无改动")
	}
}
