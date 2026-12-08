package agent

import (
	"io"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/natefinch/lumberjack.v2"
)

// LogConfig 对应 x-watch-agent.yaml 中的 log_* 配置项。
type LogConfig struct {
	Level      string `json:"log_level,omitempty"`
	File       string `json:"log_file,omitempty"`
	MaxSize    int    `json:"log_max_size,omitempty"`
	MaxBackups int    `json:"log_max_backups,omitempty"`
	MaxAge     int    `json:"log_max_age,omitempty"`
	Compress   bool   `json:"log_compress,omitempty"`
}

// DefaultLogConfig 返回内置日志默认值。
func DefaultLogConfig() LogConfig {
	return LogConfig{
		Level:      "info",
		File:       "",
		MaxSize:    100,
		MaxBackups: 3,
		MaxAge:     28,
		Compress:   true,
	}
}

func normalizeLogConfig(c LogConfig) LogConfig {
	d := DefaultLogConfig()
	if strings.TrimSpace(c.Level) == "" {
		c.Level = d.Level
	}
	if c.MaxSize <= 0 {
		c.MaxSize = d.MaxSize
	}
	if c.MaxBackups < 0 {
		c.MaxBackups = d.MaxBackups
	}
	if c.MaxAge <= 0 {
		c.MaxAge = d.MaxAge
	}
	return c
}

func parseLogLevel(s string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

var logCloser io.Closer

// SetupLogging 初始化 Go 标准库 slog（文本格式）。
// log_file 留空时写 stdout，不落盘；配置后使用 lumberjack 按大小/份数/天数切割并可选压缩旧日志。
func SetupLogging(cfg LogConfig) error {
	cfg = normalizeLogConfig(cfg)
	if logCloser != nil {
		_ = logCloser.Close()
		logCloser = nil
	}
	var w io.Writer = os.Stdout
	if file := strings.TrimSpace(cfg.File); file != "" {
		path := resolveLogPath(file)
		if dir := filepath.Dir(path); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
		}
		lj := &lumberjack.Logger{
			Filename:   path,
			MaxSize:    cfg.MaxSize,
			MaxBackups: cfg.MaxBackups,
			MaxAge:     cfg.MaxAge,
			Compress:   cfg.Compress,
			LocalTime:  true,
		}
		w = lj
		logCloser = lj
	}
	logger := slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{
		Level: parseLogLevel(cfg.Level),
	}))
	slog.SetDefault(logger)
	// 旧代码里的 log.Printf 全部桥接到 slog，保持单套格式与单一输出目标。
	log.SetOutput(&slogWriter{logger: logger})
	log.SetFlags(0)
	log.SetPrefix("")
	return nil
}

// CloseLogging 关闭当前日志文件句柄。主要用于测试与显式释放；日常运行由进程退出回收。
func CloseLogging() {
	if logCloser != nil {
		_ = logCloser.Close()
		logCloser = nil
	}
}

func resolveLogPath(p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	if exe, err := os.Executable(); err == nil {
		if dir := filepath.Dir(exe); dir != "" {
			return filepath.Join(dir, p)
		}
	}
	return p
}

// slogWriter 把标准 log 包的单行输出转成 slog INFO 日志。
type slogWriter struct {
	logger *slog.Logger
}

func (w *slogWriter) Write(p []byte) (int, error) {
	msg := strings.TrimRight(string(p), "\r\n")
	if msg != "" {
		w.logger.Info(msg)
	}
	return len(p), nil
}
