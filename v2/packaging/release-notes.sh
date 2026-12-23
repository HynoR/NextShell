#!/usr/bin/env bash
# release-notes.sh <version>: print the "## <version>" section of v2/CHANGELOG.md, without its
# heading, then how to open an unsigned package; fail when the section is missing or empty.
set -euo pipefail
version=${1:?usage: release-notes.sh <version>}
notes=$(awk -v h="## $version" '$0 == h {on = 1; next} /^## / {on = 0} on' "$(dirname "$0")/../CHANGELOG.md")
[[ -n ${notes//[[:space:]]/} ]] || { echo "no '## $version' section in v2/CHANGELOG.md" >&2; exit 1; }
printf '%s\n' "$notes"
cat <<'EOF'

### 首次打开

安装包未签名，系统会拦截一次。

- macOS：先双击打开一次，再到「系统设置 → 隐私与安全性」点「仍要打开」；或运行 `xattr -dr com.apple.quarantine /Applications/NextShell.app`。
- Windows：SmartScreen 提示时点「更多信息 → 仍要运行」。
EOF
