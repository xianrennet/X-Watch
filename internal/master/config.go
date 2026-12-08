// Package master 主控节点：配置文件 x-watch.yaml（管理员账号、监听地址、数据目录）。
// 配置文件中密码以 AES-256-GCM 密文保存，可在配置文件里直接改用户名与密码。
// 使用极简 YAML 读写（纯标准库，无需第三方依赖）；启动时会自动迁移旧版 config.json。
//
// Author: xianrennet@qq.com
package master

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"x-watch/internal/common"
)

const (
	// ConfigFileName 配置文件默认文件名（与可执行文件同目录）。
	ConfigFileName = "x-watch.yaml"
	// LegacyConfigFileName 旧版 JSON 配置文件名，启动时自动迁移到 ConfigFileName。
	LegacyConfigFileName = "config.json"
	// LegacyYAMLConfigFileName 旧版 YAML 配置文件名（当时产品名为 X-Sentry），启动时自动迁移。
	LegacyYAMLConfigFileName = "x-sentry.yaml"
	// DefaultAdminUser 初始用户名。
	DefaultAdminUser = "admin"
	// DefaultAdminPass 初始密码（首次启动写入配置文件后即为密文）。
	DefaultAdminPass = "x-watch123"

	encPrefix = "ENC["
	encSuffix = "]"
)

// Config 主控配置（x-watch.yaml）。
type Config struct {
	Listen        string `json:"listen"`          // 监听地址，如 :18080
	DataDir       string `json:"data_dir"`        // 数据目录（相对路径以程序目录为基准）
	AdminUser     string `json:"admin_user"`      // 管理员用户名
	AdminPassword string `json:"admin_password"`  // 管理员密码（密文，ENC[...]；填明文会在启动时自动加密写入）
	Token         string `json:"token,omitempty"` // 可选：固定 Agent 接入令牌

	path      string // 配置文件绝对路径
	passPlain string // 解密后的密码（仅内存中使用）
}

// ProgramDir 返回可执行文件所在目录（找不到时退回当前工作目录）。
func ProgramDir() string {
	if exe, err := os.Executable(); err == nil {
		if p, err2 := filepath.EvalSymlinks(exe); err2 == nil {
			exe = p
		}
		return filepath.Dir(exe)
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return "."
}

// DefaultConfigPath 默认配置文件路径：程序所在目录/x-watch.yaml。
func DefaultConfigPath() string {
	return filepath.Join(ProgramDir(), ConfigFileName)
}

// LoadConfig 读取配置；不存在则按默认值创建。
func LoadConfig(path string) (*Config, error) {
	if strings.TrimSpace(path) == "" {
		path = DefaultConfigPath()
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	c := &Config{
		Listen:        ":18080",
		DataDir:       "data",
		AdminUser:     DefaultAdminUser,
		AdminPassword: "",
		path:          path,
	}

	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		// 兼容升级：旧版 x-sentry.yaml 直接迁移为 x-watch.yaml（旧文件保留作备份）
		oldYAML := filepath.Join(filepath.Dir(path), LegacyYAMLConfigFileName)
		if lb, e := os.ReadFile(oldYAML); e == nil && strings.TrimSpace(string(lb)) != "" {
			fixed, _ := normalizeConfigBrand(lb)
			if e = os.WriteFile(path, fixed, 0o644); e == nil {
				log.Printf("[config] 已把旧版 %s 迁移为 %s（旧文件保留）", LegacyYAMLConfigFileName, filepath.Base(path))
				raw, err = os.ReadFile(path)
			}
		}
	}
	if errors.Is(err, os.ErrNotExist) {
		// 兼容升级：旧版 config.json 自动迁移为 x-watch.yaml（旧文件保留作备份）
		legacy := filepath.Join(filepath.Dir(path), LegacyConfigFileName)
		if lb, e := os.ReadFile(legacy); e == nil && json.Unmarshal(lb, c) == nil {
			c.path = path
			if e = c.Save(); e != nil {
				return nil, fmt.Errorf("迁移旧配置文件失败: %v", e)
			}
			log.Printf("[config] 已把旧版 %s 迁移为 %s（旧文件保留）", LegacyConfigFileName, path)
			raw, err = os.ReadFile(path)
		}
	}
	switch {
	case err == nil:
		// 老版本生成的注释头里带旧产品名，启动时就地改成 X-Watch（只动注释行，不影响键值）
		if fixed, ok := normalizeConfigBrand(raw); ok {
			if e := os.WriteFile(path, fixed, 0o644); e == nil {
				raw = fixed
				log.Printf("[config] 已把配置文件里的旧产品名更新为 X-Watch: %s", path)
			}
		}
		if e := decodeYAMLConfig(raw, c); e != nil {
			return nil, fmt.Errorf("配置文件 %s 格式错误: %v", path, e)
		}
	case errors.Is(err, os.ErrNotExist):
		// 首次运行：生成默认配置（密码已是密文）
		c.AdminPassword = encryptSecret(DefaultAdminPass)
		if e := c.Save(); e != nil {
			return nil, fmt.Errorf("创建配置文件失败: %v", e)
		}
		log.Printf("[config] 已创建配置文件: %s（初始账号 %s / %s，请尽快修改密码）", path, DefaultAdminUser, DefaultAdminPass)
	default:
		return nil, fmt.Errorf("读取配置文件失败: %v", err)
	}

	// 归一化
	if strings.TrimSpace(c.Listen) == "" {
		c.Listen = ":18080"
	}
	if strings.TrimSpace(c.DataDir) == "" {
		c.DataDir = "data"
	}
	if strings.TrimSpace(c.AdminUser) == "" {
		c.AdminUser = DefaultAdminUser
	}
	c.path = path

	// Agent 接入令牌：密文解密到内存 / 明文立即加密回写，保证配置文件中不落明文。
	if t := strings.TrimSpace(c.Token); t != "" {
		if plain, ok := decryptSecret(t); ok {
			c.Token = plain
		} else if !isCipher(t) {
			c.Token = t
			if e := c.Save(); e != nil {
				return nil, fmt.Errorf("加密并回写 Agent 令牌失败: %v", e)
			}
			log.Printf("[config] 检测到明文 Agent 令牌，已加密写入 %s", path)
		}
	}

	// 密码：密文解密 / 明文自动加密回写 / 留空用默认
	switch {
	case strings.TrimSpace(c.AdminPassword) == "":
		c.passPlain = DefaultAdminPass
		c.AdminPassword = encryptSecret(DefaultAdminPass)
		if e := c.Save(); e != nil {
			log.Printf("[config] 回写默认密码失败: %v", e)
		}
	case isCipher(c.AdminPassword):
		plain, ok := decryptSecret(c.AdminPassword)
		if !ok {
			return nil, fmt.Errorf("配置文件 %s 中的 admin_password 无法解密，请删除该字段后重启（将恢复为默认密码 %s）", path, DefaultAdminPass)
		}
		c.passPlain = plain
	default:
		// 用户手填了明文：立即加密回写，保证磁盘上不留明文
		c.passPlain = c.AdminPassword
		c.AdminPassword = encryptSecret(c.passPlain)
		if e := c.Save(); e != nil {
			return nil, fmt.Errorf("加密并回写密码失败: %v", e)
		}
		log.Printf("[config] 检测到明文密码，已加密写入 %s", path)
	}
	return c, nil
}

// Save 写回配置文件（权限 0600）。
func (c *Config) Save() error {
	if c.path == "" {
		c.path = DefaultConfigPath()
	}
	if err := os.MkdirAll(filepath.Dir(c.path), 0o755); err != nil {
		return err
	}
	b := c.yamlBytes()
	tmp := c.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, c.path)
}

// yamlQuote 用 JSON 字符串语法输出标量（JSON 字符串是合法的 YAML 双引号标量），
// 可安全处理密码中的冒号、#、空格等特殊字符。
func yamlQuote(v string) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func yamlScalar(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		var v string
		if json.Unmarshal([]byte(s), &v) == nil {
			return v
		}
	}
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'")
	}
	if i := strings.Index(s, " #"); i >= 0 { // 行内注释
		s = strings.TrimSpace(s[:i])
	}
	return s
}

// decodeYAMLConfig 解析扁平 YAML（key: value）。
// 同时兼容旧版 JSON 内容，方便仍用 -config 指向 config.json 的部署平滑过渡。
func decodeYAMLConfig(b []byte, c *Config) error {
	text := strings.TrimSpace(string(b))
	if strings.HasPrefix(text, "{") {
		return json.Unmarshal(b, c)
	}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		i := strings.Index(line, ":")
		if i < 0 {
			continue
		}
		k, v := strings.TrimSpace(line[:i]), yamlScalar(line[i+1:])
		switch k {
		case "listen":
			c.Listen = v
		case "data_dir":
			c.DataDir = v
		case "admin_user":
			c.AdminUser = v
		case "admin_password":
			c.AdminPassword = v
		case "token":
			c.Token = v
		}
	}
	return nil
}

// legacyBrandNames 是产品旧名（X-Sentry 时期）。旧配置的注释头里可能还带着，
// 启动时只改注释行，键值行与密文口令保持原样。
var legacyBrandNames = []string{"X-SENTRY", "X-Sentry", "x-sentry", "XSentry"}

// normalizeConfigBrand 把配置注释里的旧产品名改成 X-Watch，返回新内容与是否改动。
func normalizeConfigBrand(raw []byte) ([]byte, bool) {
	if len(raw) == 0 {
		return raw, false
	}
	lines := strings.Split(string(raw), "\n")
	changed := false
	for i, ln := range lines {
		if !strings.HasPrefix(strings.TrimSpace(ln), "#") {
			continue
		}
		for _, old := range legacyBrandNames {
			if strings.Contains(ln, old) {
				ln = strings.ReplaceAll(ln, old, "X-Watch")
				changed = true
			}
		}
		lines[i] = ln
	}
	if !changed {
		return raw, false
	}
	return []byte(strings.Join(lines, "\n")), true
}

// yamlBytes 生成人类可读的 YAML 配置文件。
func (c *Config) yamlBytes() []byte {
	var sb strings.Builder
	sb.WriteString("# X-Watch 主控配置文件（修改后重启主控生效）\n")
	sb.WriteString("# 管理员密码与 Agent 令牌都会以 ENC[...] 密文回写；直接填明文也可以，启动时自动加密。\n")
	sb.WriteString("listen: " + yamlQuote(c.Listen) + "\n")
	sb.WriteString("data_dir: " + yamlQuote(c.DataDir) + "\n")
	sb.WriteString("admin_user: " + yamlQuote(c.AdminUser) + "\n")
	sb.WriteString("admin_password: " + yamlQuote(c.AdminPassword) + "\n")
	if strings.TrimSpace(c.Token) != "" {
		sb.WriteString("token: " + yamlQuote(encryptSecret(c.Token)) + "\n")
	}
	return []byte(sb.String())
}

// Path 配置文件绝对路径。
func (c *Config) Path() string { return c.path }

// ResolveDataDir 返回数据目录绝对路径（相对路径基于程序目录）。
func (c *Config) ResolveDataDir() string {
	dir := c.DataDir
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(ProgramDir(), dir)
	}
	return filepath.Clean(dir)
}

// DBPath SQLite 数据库文件路径。
func (c *Config) DBPath() string {
	return filepath.Join(c.ResolveDataDir(), "x-watch.db")
}

// User 当前管理员用户名。
func (c *Config) User() string { return c.AdminUser }

// PasswordIsDefault 是否仍使用初始密码。
func (c *Config) PasswordIsDefault() bool { return c.passPlain == DefaultAdminPass }

// CheckCreds 校验账号密码（常量时间比较，避免时序推断）。
func (c *Config) CheckCreds(user, pass string) bool {
	if c == nil || c.AdminUser == "" || c.passPlain == "" {
		return false
	}
	uOK := subtle.ConstantTimeCompare([]byte(user), []byte(c.AdminUser)) == 1
	pOK := subtle.ConstantTimeCompare([]byte(pass), []byte(c.passPlain)) == 1
	return uOK && pOK
}

// SetPassword 修改管理员密码：立即加密并写回配置文件，失败时回滚内存状态。
func (c *Config) SetPassword(plain string) error {
	oldPlain, oldCipher := c.passPlain, c.AdminPassword
	c.passPlain = plain
	c.AdminPassword = encryptSecret(plain)
	if err := c.Save(); err != nil {
		c.passPlain, c.AdminPassword = oldPlain, oldCipher
		return err
	}
	return nil
}

// ---------- 密文兼容封装（AES-256-GCM，实现见 internal/common） ----------

func isCipher(s string) bool { return common.IsCipher(s) }

func encryptSecret(plain string) string { return common.EncryptSecret(plain) }

func decryptSecret(s string) (string, bool) { return common.DecryptSecret(s) }
