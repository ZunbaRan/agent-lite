package shell

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// Handing web pages, files and folders to the system's own apps.

// opener is the program that opens something on one system. raw, where set,
// is the whole command line, for Explorer: it does not read a quoted
// argument the usual way.
type opener struct {
	name string
	args []string
	raw  string
}

func urlOpener(goos, link string) opener {
	switch goos {
	case "darwin":
		return opener{name: "open", args: []string{link}}
	case "windows":
		return opener{name: "rundll32.exe", args: []string{"url.dll,FileProtocolHandler", link}}
	default:
		return opener{name: "xdg-open", args: []string{link}}
	}
}

func pathOpener(goos, path string) opener {
	switch goos {
	case "darwin":
		return opener{name: "open", args: []string{path}}
	case "windows":
		return opener{name: "explorer.exe", args: []string{path}}
	default:
		return opener{name: "xdg-open", args: []string{path}}
	}
}

func revealOpener(goos, path string) opener {
	switch goos {
	case "darwin":
		return opener{name: "open", args: []string{"-R", path}}
	case "windows":
		// Explorer takes backslashes only. A Windows path holds no quotes.
		path = strings.ReplaceAll(path, "/", `\`)
		return opener{name: "explorer.exe", args: []string{"/select," + path}, raw: `explorer.exe /select,"` + path + `"`}
	default:
		// There is no common way to select a file: show its folder.
		return opener{name: "xdg-open", args: []string{filepath.Dir(path)}}
	}
}

// start runs the opener without waiting for it. Explorer exits with an error
// even when it works, so only failing to start counts.
func (o opener) start() error {
	cmd := exec.Command(o.name, o.args...)
	if o.raw != "" {
		setRawCommandLine(cmd, o.raw)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// openExternalURL opens a web page in the user's browser.
func openExternalURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return err
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("refusing to open a link that is not a web page")
	}
	return urlOpener(runtime.GOOS, u.String()).start()
}

// openLocalPath opens a folder in the file manager, or a file in its app.
func openLocalPath(path string) error {
	abs, err := existingPath(path)
	if err != nil {
		return err
	}
	return pathOpener(runtime.GOOS, abs).start()
}

// revealInFileManager shows a file selected in its folder.
func revealInFileManager(path string) error {
	abs, err := existingPath(path)
	if err != nil {
		return err
	}
	return revealOpener(runtime.GOOS, abs).start()
}

func existingPath(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", fmt.Errorf("no path to open: %w", os.ErrNotExist)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(abs); err != nil {
		return "", err
	}
	return abs, nil
}

// fileManagerName is what the user calls the system's file manager.
func (s *Shell) fileManagerName() string {
	switch runtime.GOOS {
	case "darwin":
		return "Finder"
	case "windows":
		return s.tr("资源管理器", "Explorer")
	default:
		return s.tr("文件管理器", "Files")
	}
}
