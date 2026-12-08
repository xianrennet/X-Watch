package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// AgentConfigFileName 是 Agent 默认配置文件名（放在程序所在目录）。
const AgentConfigFileName = "x-watch-agent.yaml"

// FileConfig 是 x-watch-agent.yaml 的可配置项。
// 命令行显式参数优先；配置文件只提供缺省值，便于服务/计划任务免改命令行升级配置。
type FileConfig struct {
	Master      string    `json:"master,omitempty"`
	Token       string    `json:"token,omitempty"`
	Name        string    `json:"name,omitempty"`
	AdvertiseIP string    `json:"advertise_ip,omitempty"`
	IDFile      string    `json:"idfile,omitempty"`
	PollSec     int       `json:"poll,omitempty"`
	UseWS       *bool     `json:"ws,omitempty"`
	Log         LogConfig `json:"log"`
}

// DefaultAgentConfigPath 返回程序目录下的默认配置文件路径。
func DefaultAgentConfigPath() string {
	if exe, err := os.Executable(); err == nil {
		if dir := filepath.Dir(exe); dir != "" {
			return filepath.Join(dir, AgentConfigFileName)
		}
	}
	return AgentConfigFileName
}

// DefaultFileConfig 返回配置文件缺省值（未写文件时也用这套日志默认值）。
func DefaultFileConfig() FileConfig {
	return FileConfig{
		IDFile:  "agent.id",
		PollSec: 5,
		UseWS:   boolPtr(true),
		Log:     DefaultLogConfig(),
	}
}

func boolPtr(v bool) *bool { return &v }

// LoadFileConfig 读取 Agent 配置文件。文件不存在时返回默认配置，不报错。
// 复用主控 x-watch.yaml 的极简 YAML 风格：key: value，# 开头为注释，支持 JSON 对象。
func LoadFileConfig(path string) (FileConfig, error) {
	cfg := DefaultFileConfig()
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return cfg, err
	}
	text := strings.TrimSpace(string(b))
	if text == "" {
		return cfg, nil
	}
	if strings.HasPrefix(text, "{") {
		if err := json.Unmarshal(b, &cfg); err != nil {
			return cfg, err
		}
		normalizeFileConfig(&cfg)
		return cfg, nil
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
		case "master":
			cfg.Master = v
		case "token":
			cfg.Token = v
		case "name":
			cfg.Name = v
		case "advertise_ip":
			cfg.AdvertiseIP = v
		case "idfile":
			cfg.IDFile = v
		case "poll":
			if n, err := strconv.Atoi(v); err == nil {
				cfg.PollSec = n
			}
		case "ws":
			if b, ok := parseBool(v); ok {
				cfg.UseWS = boolPtr(b)
			}
		case "log_level":
			cfg.Log.Level = v
		case "log_file":
			cfg.Log.File = v
		case "log_max_size":
			if n, err := strconv.Atoi(v); err == nil {
				cfg.Log.MaxSize = n
			}
		case "log_max_backups":
			if n, err := strconv.Atoi(v); err == nil {
				cfg.Log.MaxBackups = n
			}
		case "log_max_age":
			if n, err := strconv.Atoi(v); err == nil {
				cfg.Log.MaxAge = n
			}
		case "log_compress":
			if b, ok := parseBool(v); ok {
				cfg.Log.Compress = b
			}
		}
	}
	normalizeFileConfig(&cfg)
	return cfg, nil
}

func normalizeFileConfig(cfg *FileConfig) {
	if cfg.IDFile == "" {
		cfg.IDFile = "agent.id"
	}
	if cfg.PollSec <= 0 {
		cfg.PollSec = 5
	}
	if cfg.UseWS == nil {
		cfg.UseWS = boolPtr(true)
	}
	cfg.Log = normalizeLogConfig(cfg.Log)
}

func yamlScalar(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, " #"); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		return s[1 : len(s)-1]
	}
	return s
}

func parseBool(v string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true, true
	case "0", "false", "no", "off":
		return false, true
	}
	return false, false
}
