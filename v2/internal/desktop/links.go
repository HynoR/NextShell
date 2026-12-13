package desktop

import (
	"errors"
	"fmt"
	"os"

	"nextshell.dev/v2/internal/model"
)

// OpenFolder shows a local folder ("~/" is the home directory) in the file manager.
func (p *Platform) OpenFolder(dir string) error {
	dir, e := LocalPath(dir)
	if e != nil {
		return e
	}
	if fi, e := os.Stat(dir); e != nil {
		return e
	} else if !fi.IsDir() {
		return fmt.Errorf("%s 不是目录", dir)
	}
	return p.openWith(fileURL(dir), "无法在文件管理器中打开")
}

func (p *Platform) SetURLopener(fn func(string)) { p.mu.Lock(); p.urlOpener = fn; p.mu.Unlock() }
func (p *Platform) OpenURL(raw string) error {
	if e := model.ValidateTerminalURL(raw); e != nil {
		return e
	}
	return p.openWith(raw, "无法打开链接")
}

// openWith hands url to the opener the window set, and fails with failure when there is none.
func (p *Platform) openWith(url, failure string) error {
	p.mu.Lock()
	fn := p.urlOpener
	p.mu.Unlock()
	if fn == nil {
		return errors.New(failure)
	}
	fn(url)
	return nil
}
