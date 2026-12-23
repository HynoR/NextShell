package main

import (
	"errors"
	"log"
	"os"

	"github.com/egoist/mygo"
	"nextshell.dev/v2/internal/appui"
	"nextshell.dev/v2/internal/desktop"
	"nextshell.dev/v2/internal/storage"
)

// openProfile opens the profile, or explains in a dialog why it cannot and exits: a GUI app that only
// logs its error closes before anyone sees why. one has the profile's lock.
func openProfile(path string, keys storage.KeyStore, args []string, one *single) *desktop.Platform {
	p, e := desktop.OpenWith(path, keys)
	if e == nil {
		return p
	}
	log.Print(e)
	mygo.App.OnQuit(one.release) // nothing is open, and Relaunch starts the new process right after this
	mygo.App.WhenReady(func() {
		one.ready(mygo.App.Focus) // the dialog is all there is to show
		go func() {
			restored := cannotOpen(path, keys, e)
			one.quitting()
			if restored {
				mygo.App.Relaunch(args...)
			} else {
				mygo.App.Quit()
			}
		}()
	})
	if e = mygo.App.Run(); e != nil {
		log.Fatal(e)
	}
	os.Exit(1)
	return nil
}

// notResponding tells that the process that has the profile does not answer, and exits. 重试 starts over.
func notResponding(path string, args []string) {
	mygo.App.WhenReady(func() {
		go func() {
			r, e := mygo.Dialog.Message(mygo.MessageOptions{Type: mygo.MessageWarning, Message: "NextShell 已在运行，但没有响应",
				Detail:  "同一个配置只能由一个 NextShell 打开。请稍后重试，或先结束没有响应的 NextShell。\n\n配置文件：" + path,
				Buttons: []string{"重试", "退出"}, DefaultButton: 0, CancelButton: 1})
			if e == nil && r.Button == 0 {
				mygo.App.Relaunch(args...)
			} else {
				mygo.App.Quit()
			}
		}()
	})
	if e := mygo.App.Run(); e != nil {
		log.Fatal(e)
	}
	os.Exit(1)
}

const keyBackupLimit = 64 << 10

// cannotOpen tells why the profile did not open. A missing device key can come back from its backup:
// it returns true once the key is back and the app should start again.
func cannotOpen(path string, keys storage.KeyStore, err error) (restored bool) {
	if errors.Is(err, storage.ErrNewerProfile) {
		r, e := mygo.Dialog.Message(mygo.MessageOptions{Type: mygo.MessageError, Message: "NextShell 打不开这个配置",
			Detail:  err.Error() + "，请安装新版本。\n\n配置文件：" + path,
			Buttons: []string{"打开发布页", "退出"}, DefaultButton: 0, CancelButton: 1})
		if e == nil && r.Button == 0 {
			if e = mygo.Shell.OpenExternal(appui.ReleasesURL); e != nil {
				log.Print(e)
			}
		}
		return false
	}
	if !errors.Is(err, storage.ErrNoKeyForSecrets) {
		mygo.Dialog.Message(mygo.MessageOptions{Type: mygo.MessageError, Message: "NextShell 打不开这个配置",
			Detail: err.Error() + "\n\n配置文件：" + path})
		return false
	}
	for {
		r, e := mygo.Dialog.Message(mygo.MessageOptions{Type: mygo.MessageWarning, Message: "已保存的密码解不开",
			Detail: "这个配置的设备密钥不在本机钥匙串里。把配置从另一台 Mac 拷过来，或者登录钥匙串被重置过，都会这样。\n\n" +
				"如果在「设置 → 关于」里备份过设备密钥，导入备份就能恢复。NextShell 不会新建密钥覆盖这些密码。\n\n配置文件：" + path,
			Buttons: []string{"导入备份…", "退出"}, DefaultButton: 0, CancelButton: 1})
		if e != nil || r.Button != 0 {
			return false
		}
		paths, _ := mygo.Dialog.Open(mygo.OpenDialogOptions{Title: "选择设备密钥备份",
			Filters: []mygo.FileFilter{{Name: "设备密钥备份", Extensions: []string{"json"}}}})
		if len(paths) != 1 {
			continue
		}
		if e = restoreKey(path, keys, paths[0]); e == nil {
			return true
		}
		mygo.Dialog.Message(mygo.MessageOptions{Type: mygo.MessageError, Message: "没能恢复设备密钥", Detail: e.Error()})
	}
}

func restoreKey(path string, keys storage.KeyStore, file string) error {
	if st, e := os.Stat(file); e != nil {
		return e
	} else if st.Size() > keyBackupLimit {
		return errors.New("这不是 NextShell 的设备密钥备份文件")
	}
	b, e := os.ReadFile(file)
	if e != nil {
		return e
	}
	return storage.RestoreDeviceKey(path, keys, b)
}
