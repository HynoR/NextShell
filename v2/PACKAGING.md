# 打包与发布 NextShell 2

```sh
cd v2 && go tool mygo build -skip-dmg    # -> dist/darwin-arm64/NextShell.app(本机自用,约 25 MB)
```

- CLI 是 `go.mod` 里的 Go tool(mygo v0.9.0),配置在 `mygo.json`:名称 `NextShell`,标识 `io.github.hynor.nextshell`,版本(见下「发布」),入口 `./cmd/nextshell`,macOS ad-hoc 签名,Linux 包只依赖 GTK 3(`linux.webview: false`,不依赖 WebKitGTK;托盘图标用 libayatana-appindicator3,运行时按需加载,没有它时设置里不出现托盘选项)。应用每次运行都锁住数据库旁的 `<数据库>.lock`,再次启动同一配置只会把已在运行的窗口显示出来(通过临时目录里的 socket),窗口隐藏后在没有托盘宿主的桌面上也这样找回。
- `dist/` 已被 git 忽略。发布构建由 mygo 自动加 `-tags mygo_nodownload,mygo_noinspector`,不带 `nextshell_devtools`,所以没有 DevTools/`--agent-test`。
- 图标 `packaging/icon.png` 由 `go run packaging/icon.go`(在 `v2/` 下)生成;mygo 从它生成 `.icns`。
- 窗口、菜单栏(About / 设置 ⌘, / Hide / Quit)、退出确认与 `go run` 一致;默认 profile 仍是 `~/Library/Application Support/NextShell-v2/nextshell.db`。

## 安装

把 `NextShell.app` 拖进 `/Applications`。本机构建的应用是 ad-hoc 签名且没有隔离属性,直接双击即可。若是经 AirDrop/下载拷来的,首次双击被拦后,到「系统设置 → 隐私与安全性」点「仍要打开」(或 `xattr -dr com.apple.quarantine /Applications/NextShell.app`)。

Cmd+W:主窗口关当前标签,设置/远程编辑器窗口关自己(菜单里没有 Close Window,否则菜单会截走主窗口的 Cmd+W)。需要退出确认时应用会请求前置;若在后台(如 Dock → Quit),macOS 14+ 可能不允许应用自行激活,此时 Dock 图标持续跳动,点开即见确认框。

试用不碰真实数据:`open -n dist/darwin-arm64/NextShell.app --args --db /tmp/try/t.db`。

## DMG

去掉 `-skip-dmg` 即生成 `nextshell-<版本>-arm64.dmg`(`darwin/universal` 为 `nextshell-<版本>.dmg`)。mygo 在输出目录里挂载临时镜像,输出目录在外置卷上时 `hdiutil attach` 会报「权限被拒绝」(此环境复现),此时用 `-o <内置磁盘上的目录>`。

## 发布(GitHub Actions)

流程在 `.github/workflows/v2-release.yml`,产物都是**未签名**的包:macOS ad-hoc、Windows 无签名、不公证、不配自动更新(没有 `updates`、没有密钥)。

1. 改 `v2/mygo.json` 的 `version`(如 `2.0.0-rc1`),在 `v2/CHANGELOG.md` 加 `## 2.0.0-rc1` 一节(整节原样成为 release 说明,写给用户看;`packaging/release-notes.sh` 在后面自动附上「首次打开」)。
   **同时更新 URL 里的 tag 和桥版本**:`nextshell-plugin/.mcp.json`、`nextshell-plugin/README.md`、`packages/mcp/README.md` 和 CHANGELOG 里都有 `…/releases/download/v<版本>/nextshell-mcp-<桥版本>.tgz`。桥版本是 `packages/mcp/package.json` 的 `version`,改了桥(含 `tools.generated.json`)要先升它。tag 运行会检查 `.mcp.json` 的 URL(不符立即失败),`packages/mcp` 的测试检查它与桥版本一致。
2. 推到分支 `v2`。改动了工作流、`v2/mygo.json` 或 `v2/packaging/**` 的推送会跑**只构建**模式:在三个原生 runner 上打包(测试由同一次推送的 `v2.yml` 跑),包留在这次运行的 artifacts 里(保留 7 天),不创建 release。打 tag 之前先等它和 `v2.yml` 通过,并看一遍包。
3. 打 tag 并推送:`git tag v2.0.0-rc1 && git push origin v2.0.0-rc1`。tag 必须是 `v` + `mygo.json` 的版本,不符立即失败(`packaging/check-version.sh`,本机可跑:`packaging/check-version.sh v2.0.0-rc1`)。

tag 运行的顺序:版本检查(含插件 URL)→ `go vet` + `go test ./...`(Linux);竞态检测同时跑,不含基本单协程的界面和同步引擎包 → 三平台和 MCP 桥并行打包 → 全部成功后才发布(`gh release create --latest=false`,版本含「-」时加 `--prerelease`,说明取自 CHANGELOG 对应小节,附 `SHA256SUMS.txt`)。上传期间 release 是草稿,上传完才公开。

| 平台 | runner | 产物 |
|---|---|---|
| macOS | `macos-latest` | `NextShell-<版本>-macos-universal.dmg`、`.zip`(`ditto -c -k --keepParent`) |
| Windows | `windows-latest`(mygo 自己下载 NSIS) | `NextShell-<版本>-windows-{amd64,arm64}-setup.exe`、`NextShell-<版本>-windows-{amd64,arm64}.zip`(`NextShell.exe` + `ghostty-vt.dll` + 许可证) |
| Linux | `ubuntu-latest` | `NextShell-<版本>-linux-amd64.{tar.gz,deb,rpm}`(不出 PKGBUILD,不带 `install.sh`);deb/rpm 装 `/usr/bin/nextshell`(`linux.command`) |
| MCP 桥 | `ubuntu-latest` | `nextshell-mcp-<桥版本>.tgz`(`packages/mcp` 构建后 `npm pack`,发布前用 `npx -y ./file.tgz --help` 冒烟) |

`@nextshell/mcp` 不在 npm 上,桥作为 release 附件发布,插件用 URL 运行它:`npx --allow-remote=root -y <URL>`。`--allow-remote=root` 不能省:npm 12 默认(`allow-remote=none`)拒绝 URL 包(`EALLOWREMOTE`),root 只放行命令行上的这一个;npm 10/11 接受这个选项。注意 npm 把 `./file.tgz` 按仓库根的 `package.json` 解析,本机试 tgz 要在仓库外的目录里。

文件名由工作流统一成纯 ASCII(mygo 给 deb/rpm 的版本是 `2.0.0~rc1`,GitHub 可能改写 `~`)。某一步缺文件会让该任务失败,不会默默少发。

mygo 会把它更新器用的文件清单 `.mygo-files` 写进 Linux 应用目录;NextShell 不用 mygo 的更新器,所以 tar.gz 解包重打时排除它,deb 由 `packaging/strip-mygo-files.sh` 重打去掉(连同 md5sums 里那一行)。rpm 仍带着这个 59 字节的清单(`/opt/nextshell/.mygo-files`):重打 rpm 需要 rpmbuild 和 spec,暂未处理。

许可证:`mygo.json` 的 `resources` 让每个包都带上仓库的 `LICENSE` 和 `packaging/THIRD_PARTY_NOTICES.txt`(macOS 在 `Contents/Resources`,签名之前放入;其余平台在程序旁边)。后者由 `go run ./packaging/notices > packaging/THIRD_PARTY_NOTICES.txt` 生成,改了 `go.mod` 要重新生成,`go test ./packaging/notices` 会检查。Go 模块以外的部分(Go 自身、libghostty-vt 及其组件、终端配色)写在 `packaging/notices/other.txt`,升级 mygo 时人工核对。

和 1.x 的隔离:

- `release-electron.yml` 对每个 tag 触发,所以它的 `tags-ignore` 排除了 `v2.*`;1.x 的 `v0.*` tag 不受影响。GitHub 用 tag 所在提交里的工作流文件,所以这个改动必须在被打 tag 的提交里。
- 1.x 的更新检查读仓库的 latest release。这里一律 `--latest=false`,正式版也一样,latest 仍是 1.x。2.x 的「设置 → 关于 → 检查更新」读 releases 列表,只认 `v2.*` tag(预发布后缀只认 `rcN` / `betaN` / `alphaN`),不受 latest 影响。**发正式版 2.0.0 之前**要先决定是否把它设为 latest。
- Claude Code 插件的安装命令写明 `@v2` 分支:默认分支还是 1.x,仓库根没有 `.claude-plugin/marketplace.json`。已发布的应用会复制这条命令,所以合入 main 后也要保留 `v2` 分支。
- `v2.yml`(测试)只对分支推送和 PR 触发,tag 不再重复跑一遍;tag 的测试在 `v2-release.yml` 里。

失败重跑:构建任务失败用「Re-run failed jobs」。发布任务若中途失败,先到 Releases 删掉它留下的草稿(tag 保留),再重跑。

## 暂不做

Developer ID 签名与公证、Windows 代码签名、自动更新(`mygo keygen` + `updates`;rc1 刻意不开,装了更新配置的应用会去读仓库的 latest release)、PKGBUILD / `install.sh`、Linux arm64、i18n 目录。
