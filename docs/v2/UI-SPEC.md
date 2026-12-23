# NextShell 2 界面规范

更新:2026-12-16。本文规定界面**怎么写**;界面**放什么**见 [DESIGN.md](DESIGN.md)。

起因:几轮首页改版之后,首页、主机页、设置、终端各有一套配色、侧栏和选中样式。2026-12-16 定案:退回原有的蓝灰风格,所有界面一套样式,所有功能用同一套组件来写。

## 1. 四条硬规则

1. **一套样式。**任何界面不得有自己的配色、侧栏、卡片或按钮样式。参照界面是设置窗口、连接管理器和终端页。
2. **强调色只来自「主色」。**选中、悬停、按下、焦点、主按钮、终端光标和选区都从设置里的主色推导,不写死绿、蓝、青。含义固定的颜色除外:状态色、主机颜色、终端 ANSI 调色板。
3. **功能代码不写样式数值。**颜色、圆角、字号、控件高度只能用第 3 节的档位;按钮、卡片、侧栏、对话框只能用第 4 节的组件。缺一个组件时,先把它加进组件库,再用。
4. **先看图,再改项目。**凡是改外观,先在项目外的副本里渲染总览图(首页、终端、主机、设置、密钥,明暗各一套),产品负责人同意后才改项目。

## 2. 层次

整个应用只有三层,靠底色和细线区分,不靠阴影。

| 层 | 用在哪里 | 画法 |
|---|---|---|
| 框架 | 标题栏、左栏、活动栏、标签条、设置和主机管理的侧栏 | `kit.FrameFill`:浅色是 `Background` 向 `Text` 混 5.5%,深色是 `Surface` |
| 栏 | 命令栏、工作区标签行、页内工具栏、卡片所在的页底 | `kit.BarFill`:浅色是 `Background`,深色是 `Background` 与 `Surface` 的中间色 |
| 内容 | 终端、列表、表格、卡片、输入框、详情、选中的标签 | `kit.ContentFill`:浅色是 `Surface`,深色是 `Background`;卡片另加 1px `Border`,圆角 12,无阴影 |

- 三层的颜色都从主题字段推导,功能代码里用 `a.frame` / `a.bar` / `a.content`(带背景图透明度),不直接写颜色。
- 两层相接处只留一条 1px 细线;同色区域之间不画线。
- **窗口。**所有窗口(主窗口、设置、连接管理器、编辑器)都隐藏系统标题栏,窗口按钮位置相同(14, 13),由视图自己画 44 高的标题条(`kit.WindowBar`),`⌘W` 照旧关闭副窗口,窗口标题照旧设置(供调度中心和窗口菜单)。连接管理器的页工具栏就是它的标题条,横跨整个窗口;设置的侧栏一直延伸到窗口顶部,列表从窗口按钮下方开始,右侧内容顶部 44 高可拖动窗口,页标题就在这里;共用编辑器窗口的标签条就是标题条,单个文件的编辑器窗口标题条上写文件名。
- **标签。**所有标签条(主窗口的会话、工具、文档标签,编辑器窗口的文档标签,工作区的 SFTP / 命令库 / 监控)都用 `kit.TabStrip` + `kit.Tab` + `kit.TabText`:条高 38,标签高 33,站在条的下边。主窗口的标签条放不下时折到下一行(`kit.TabRows`),不左右滚动:每行 38 高、各有自己的下边线,选中的标签在上面几行时站在本行的线上;最多 3 行,再多就在这 3 行里上下滚动,停在整行。「+」和连接中的标签跟在最后一个标签后面,「监视网格」按钮留在第一行最右。文档标签只有一种画法(主机色条、文件图标、名称、关闭按钮里的未保存圆点)。连接中的标签也是同一形状。
- 选中的标签用 `kit.TabFace`:与它下面的内容同底色(终端页跟随终端背景),顶部 2px `Accent` 线;未选中的标签平铺在框架上。

- 阴影只给浮在界面之上的东西:对话框、菜单、命令面板、提示。浮层一律用 `floating`,只有三档:`liftMenu`(菜单、下拉)、`liftPanel`(命令面板、标签切换)、`liftDialog`(对话框,底下是 `scrim`);侧滑抽屉用 `drawer`。
- 设了背景图时,栏用 `a.pane(t)`,底用 `a.page(t)`,不另写透明度。
- 侧栏一律用 `ui.Sidebar`:没有键盘焦点时选中项是主色淡染的圆角条,有焦点时是主色实底。

- 侧栏一律用 `kit.SideColumn`,宽 `kit.SideWidth`,底色是框架层(`a.frame`):设置的侧栏配栏层底上的卡片;连接管理器的侧栏配内容层的表格(栏贴边,不留内边距)。首页没有侧栏。会话页的左栏照旧。

## 3. 档位

下面的颜色、常量和函数都在 `kit` 包里(`kit/design.go`),功能代码写作 `kit.RadiusSmall`、`kit.FontSmall`、`kit.CtrlH`。

### 颜色

只用主题里的颜色:`Background` `Surface` `SurfaceHover` `SurfacePressed` `Border` `Text` `TextMuted` `Accent*` `Success` `Warning` `Danger` `Selection` `Focus`。它们都在 `kit/design.go` 的 `kit.DesignTheme` 里定义,别处不出现 `ui.Hex` 和 `ui.RGBA`。含义固定的颜色(主机颜色 `kit.HostPaint`、状态灯 `kit.StatusLight`、终端调色板)和存储的 `#rrggbb` 的解析(`kit.ParseColor` / `kit.HexColor`)也都在 `kit/design.go`。

- 主色上的文字用 `AccentText`;淡染底上的主色文字用 `kit.AccentInk(t)`。
- 可能被选中的行里,次要文字用 `kit.MutedOnRow(t, selected)`。
- 对比度由 `kit/design_test.go` 检查,不得为了通过而放宽检查。

### 圆角

| 档位 | 值 | 用途 |
|---|---|---|
| 小 | 4 | 标签、键帽、小色块 |
| 中(`t.Radius`) | 8 | 按钮、输入框、行、侧栏项 |
| 大(`PanelRadius`) | 12 | 卡片、对话框、面板 |
| 满 | 999 | 胶囊、圆点 |

常量:`RadiusSmall`、`t.Radius`、`PanelRadius`、`RadiusFull`。圆点、竖色条、进度条都用 `RadiusFull`。功能代码里已没有数字圆角。

### 字号

| 档位 | 值 | 用途 |
|---|---|---|
| 页标题 | 20 粗 | 页面和详情栏的标题;一页只有一个,卡片里的标题用卡片条目的 13 半粗(如「关于」里的「NextShell 2」) |
| 对话框标题 | 17 粗 | 对话框、确认框 |
| 强调 | 14 半粗 | 卡片和列表里的名称 |
| 正文 | 13 | 输入、正文 |
| 次要 | 12 | 说明、表格、按钮 |
| 注释 | 11 | 分区小标题、计数、键帽 |
| 微型 | 10 | 只用于角标数字和图表刻度 |

常量依次是 `FontTitle`、`FontDialog`、`FontStrong`、`FontBody`、`FontSmall`、`FontCaption`、`FontMicro`。图标尺寸单列:`IconTiny` 12(密集行里的箭头和标记)、`IconSmall` 14(行内)、`IconSide` 16(侧栏、按钮)、`IconLarge` 28(空页面)。功能代码里已没有数字字号。

### 尺寸

间距用 `Space`(4)的倍数。控件高度:工具栏和标题栏按钮 28,输入框 `CtrlH`(30),侧栏项和列表行 32,标题栏 44。设置页的行和卡片用 `kit/design.go` 里已有的 `RowMinH`、`CardPadX`、`SectionGap`。

## 4. 组件库

组件库是独立的包 `nextshell.dev/v2/internal/appui/kit`(目录 `v2/internal/appui/kit`):档位、主题、图标和只依赖 `*ui.Context` 的组件都在里面。功能代码写作 `kit.Ghost(c, …)`、`kit.FontSmall`、`kit.Icons["server"]`。离不开应用状态的少数组件留在 `appui`,放在 `kit_*.go` 文件里:设置分组 `a.section` 与 `settingsCard`(`kit_settings.go`),栏和页的底色 `a.pane` / `a.page`、`credentialTag`(`kit_app.go`)。

| 类别 | 组件 |
|---|---|
| 按钮(`kit/buttons.go`) | `ui.PrimaryButton` / `kit.PrimaryButton`、`ui.Button`、`kit.Ghost`、`kit.IconButton` / `kit.IconButtonTip`、`kit.MiniButton` / `kit.TabIconButton`、`kit.TitleButton`、`kit.StripButton`、`kit.RowButton`、`kit.FlatButton`、`kit.RowCover`、`kit.CardButton`、`kit.TintButton`、`kit.CopyButton`、`kit.FieldButton`、`kit.PlainButton`、`kit.DangerButton` / `kit.DangerSecondary` / `kit.DangerGhost`、`kit.MoreMenu`、`kit.RowEnd` |
| 表单(`kit/form.go`) | `kit.Field`、`kit.Password`、`kit.Checks`(字段校验)、`kit.Choice`、`kit.Toggle`、`kit.Pick` / `kit.PickInline`、`kit.CompactSelect`、`kit.Well`、`kit.Swatches` / `kit.SwatchGroup` |
| 页面骨架(`kit/page.go`) | `kit.PageTitle` / `kit.PageTitleFace`(页标题)、`kit.DialogTitle`(对话框标题)、`kit.Card` / `kit.CardFace`(卡片)、`kit.SideColumn`(侧栏)、`kit.RecordPage`、`kit.Disclosure`、`kit.SectionLabel`、`kit.ToolbarDivider` |
| 窗口结构(`kit/structure.go`) | `kit.WindowBar`(每个窗口顶部 44 高的标题条)、`kit.PageToolbar`(页工具栏)、`kit.PanelToolbar`(工作面板里的紧凑工具栏)、`kit.PanelHeader` / `kit.PanelTitle`(栏和面板的 36 高表头)、`kit.DetailPane` / `kit.DetailFooter` / `kit.NoDetail`(右侧详情栏)、`kit.SectionToggle`(可折叠分区)、`kit.Banner` / `kit.EdgeBanner`(提示条,`kit.ToneInfo` / `ToneWarning` / `ToneDanger`)、`kit.EmptyState` / `kit.EmptyStateWith` / `kit.NoMatch`、`kit.Loading` / `kit.LoadingWith` / `kit.LoadingLine` / `kit.LoadError`、`kit.HostBar`、`kit.MissingKey`、`kit.SelectedRow` |
| 浮层(`kit/float.go`) | `kit.Floating` 加 `kit.LiftMenu` / `kit.LiftPanel` / `kit.LiftDialog`、`kit.Drawer`、`kit.Scrim` |
| 对话框(`kit/dialogs.go`) | `kit.Dialog`、`kit.FormDialog`(宽 `kit.DialogNarrow` 420 或 `kit.DialogWide` 520,间距 `kit.DialogGap` 14)、`kit.DialogPanel`、`kit.DialogButtons` / `kit.DialogButtonsWith`、`kit.CodeBox` / `kit.CodeBoxTone`、`kit.PrimaryDanger`、`kit.Alert` / `kit.AlertCode` / `kit.AlertWith` 与 `kit.BackOut` / `kit.Action` |
| 设置页(`appui` 的 `kit_settings.go`) | `a.section` / `a.sectionWith` 与 `settingsCard` 的各种行 |
| 导航 | `ui.Sidebar` / `ui.SidebarSection` / `ui.SidebarItem`、`ui.Badge` |
| 状态(`kit/status.go`) | `kit.Dot`、`kit.Count`、`kit.StatusPill`、`kit.Pill`、`kit.Chip`、`kit.ReadOnlyTag`、`kit.CachedChip`、`kit.DirtyDot`、`kit.Muted`、`kit.Faint`;`credentialTag`(`kit_app.go`) |
| 数据 | `kit.MeterLine`、`kit.MeterFigures`、`kit.Bars`(上传用 `kit.SecondTone`);左栏和「监控」标签的读数在 `panel_monitor.go`,延迟在 `ping.go` |

规则:

- 功能代码不直接用 `ui.ButtonBase` 拼按钮:所有按钮都在 `kit/buttons.go` 里,功能代码取一个,只加自己的布局(宽度、内边距、子元素)。没有合适的,就在那个文件里加一个。
- 新组件要同时满足:放进 `kit` 包(离不开应用状态的才放 `appui` 的 `kit_*.go`);只用第 3 节的档位;明暗两套主题、六种主色都渲染过;有一张组件图。
- 一个组件只在一个功能里用得上,也照样放进组件库。

同一类东西只有一种写法:

- **标题条。**每个窗口顶部是 `kit.WindowBar`:高 44(系统标题栏更高时取它),左右让开窗口按钮,可拖动窗口,框架层底色,底边一条细线。
- **工具栏。**页面顶部用 `kit.PageToolbar`(内边距 8/12,间距 8,栏层底色,底边细线);工作面板(文件、片段、监控工具、编辑器)里用 `kit.PanelToolbar`(内边距 6/8,间距 6,无底色无线)。
- **表头。**栏和面板顶部的标题行用 `kit.PanelHeader`:高 36,内边距 0/8/0/12,标题用 `kit.PanelTitle`,按钮在右。主机树的列标题和多选条也是它。
- **详情栏。**页面右侧显示所选项的栏用 `kit.DetailPane`:宽 `kit.DetailWidth`(320;主机表单 440),内容层底色,内边距 16/18,间距 12,按钮可固定在底部(`kit.DetailFooter`)。没选中时用 `kit.NoDetail` 居中一行说明。
- **折叠。**侧栏和面板里可折叠的分区用 `kit.SectionToggle`(分区小标题、箭头、悬停底色,计数和标记跟在标题后);表单里的折叠段用 `kit.Disclosure`(正文字号,和表单字段对齐)。两者不混用。
- **提示条。**页内或卡片里用 `kit.Banner`(圆角、淡染底、图标、正文字号);贴着工具栏或面板底边横跨整宽的用 `kit.EdgeBanner`(方角,接触边一条细线)。语气只有信息、警告、失败三种。
- **空状态。**整页或整个面板没有内容用 `kit.EmptyState` / `kit.EmptyStateWith`(可带图标和按钮);搜索没有结果用 `kit.NoMatch`(一行灰字)。活动栏这类小分区没有内容时也只写一行灰字,这是允许的。
- **等待和失败。**等待用 `kit.Loading`(占满)或 `kit.LoadingLine`(行内);用户能取消的等待用 `kit.LoadingWith`。读取失败用 `kit.LoadError`:标题、红色原因、细节,然后「重试」(`ui.Button`)等按钮。
- **标记。**连接状态的圆点只有 `kit.Dot`(8 像素,颜色经 `kit.StatusLight`);主机颜色只有 `kit.HostBar`(3×14);缺少密钥只有 `kit.MissingKey`(警告色图标)。计数一律 `kit.Count`(`ui.Badge`),状态词用 `kit.StatusPill`,`kit.Pill` 只用于短标签。
- **手画的选中行。**自己画行的列表(命令面板、片段)用 `kit.SelectedRow`:列表有键盘焦点时主色实底,否则淡染;行内次要文字用 `kit.MutedOnRow`。
- **列表。**列表和侧栏的行高都是 `kit.ListRowH`(32),主机树也是。分组标题一律 `kit.SectionLabel`,只有侧栏里用 `ui.SidebarSection`。
- **搜索。**搜索框一律 `ui.SearchField`,动词是「搜索」不是「过滤」,占位文字列出搜的字段(如「搜索名称 / 地址 / 用户名 / 标签」);`⌘F` 把键盘交给当前页面的搜索框(`kit.SearchKeys`:连接管理器、片段、进程和网络连接)。文件列表的搜索平时不显示:列表有焦点时按 `⌘F`,在路径行右侧展开,按名称筛选当前目录,`Esc` 清空并收起;没显示的文件不会被选中。首页和命令面板那种展开成结果的搜索框用 `kit.SearchBox` + `kit.SearchIcon`。
- **详情栏里的删除**用 `kit.DangerSecondary`;卡片上的删除放在「⋯」菜单里。
- **回收站**是连接管理器的一页,和密钥、代理、凭据页同一结构:操作在标题条里,主体是表格,空时 `kit.EmptyStateWith` 带图标。回收站只在这一处:它没有可设置的项,设置里不再有「回收站」页。
- **云同步状态**到处用同一个词、同一个颜色:登录失效是「需重新登录」(警告色),冲突警告色,出错危险色(`syncTone`);有问题时点击都打开「设置 › 云同步」。
- **活动栏里的条目**(实时编辑、传输)和 Agent 待批准一样用 `kit.Card`。
- **更多操作。**「⋯」按钮只有 `kit.MoreMenu`,名称「更多操作」,菜单从按钮右下展开。
- **对话框的按钮。**表单对话框一律以 `kit.DialogButtons` 结尾:右对齐,「取消」在左、主按钮在右;多出的次要按钮(「预览」「发送到全部会话…」)放在两者之间,和整件事无关的按钮(批量连接时的「全部取消」「全部信任」)放在最左(`kit.DialogButtonsWith`)。确认框用 `kit.Alert`。主按钮能否点只有一种画法:`kit.PrimaryButton(c, 文字, 禁用)`,禁用时是普通的灰按钮;不再用 `ui.PrimaryButton(...).Disabled`。「取消」永远是普通按钮,不改颜色。
- **回车规则。**回车按下的是有焦点的按钮,所以焦点只能落在不会丢数据、不会降低安全性的按钮上:删除、放弃修改、信任新主机指纹时焦点在「取消」;保存、连接、发送算安全,焦点可在主按钮。唯一的例外是「主机指纹已变化」:标题红色,主按钮是安全的「断开」,带焦点,危险的选项在左边且要再确认一次。
- **提交的键。**表单里单行字段按回车、或按 `⌘S`,等于点主按钮(主机表单、文件夹、密钥、代理、凭据、片段、文件对话框、重试登录);多行字段的回车是换行。
- **字段的问题写在字段下面。**用 `kit.Checks`:必填项空着、端口不是 1–65535 的数字、名称含 `/` 这类问题,经 `ui.Field` 的 `Error` 红字写在那个字段下,输入框描红;字段离开焦点后或按了提交后才显示,输入内容本身有错(端口)立刻显示。有问题时主按钮禁用。按钮上方那一行红字只留给「保存失败」,失败原因经 `humanize` 译成中文(`worded`)。表单校验不用 toast。
- **已保存的密码**不回显:字段里写「已保存」和一个「修改」按钮(`savedSecret`),没有存过的就是空的密码框,主机、代理、凭据三处一样。
- **说明文字**写进字段的 `Description`;一个对话框顶部最多一行灰色引言。
- **代码框。**需要逐字核对或原样阅读的内容(命令、路径、主机指纹、片段展开后的命令、路由追踪的原始输出、标签页切换时终端的最后几行)放进 `kit.CodeBox`;说明出了问题的(变化了的主机指纹)用 `kit.CodeBoxTone(c, kit.ToneDanger)`,不在调用处改它的底色和边框。
- **复制的反馈。**菜单项和带名字的按钮复制后弹 toast「已复制<内容>」(`a.copy`,如「已复制地址」「已复制命令行」);紧挨着值本身的复制按钮(详情栏里的地址)在原处显示「已复制」,不弹 toast。菜单里复制命令一律叫「复制命令」,进程的叫「复制命令行」。
- **进度。**按钮自己发起的等待写在按钮上(「正在读取…」「正在导入…」,按钮禁用);后台任务(传输、批量连接)的进度进活动栏;整页等待用 `kit.Loading`。
- **列表的键和菜单。**文件列表、主机树、密钥 / 代理 / 凭据表格、片段列表一样:`Delete`(Mac 上 `⌘⌫`)删除所选(先确认,或移入回收站),`F2` 重命名或编辑;右键菜单有同样的两项,删除放最后、红色。
- **菜单文字的省略号。**点了先弹对话框或确认的项以「…」结尾(「删除…」「绑定认证…」「编辑…」);立即生效的(原地重命名、「重命名分组」、删除一条历史)不加。
- **对话框尺寸。**表单对话框只有两种宽度:`kit.DialogNarrow`(420,简单表单和确认)和 `kit.DialogWide`(520,带表格或字段多的表单);各部分间距统一为 `kit.DialogGap`(14)。

## 5. 怎么保证不再走偏

1. **自动检查(只减不增)。**`TestStyleBaseline`(`kit_test.go`)统计功能代码里的五类写法:`ui.Hex` / `ui.RGBA`、数字圆角、数字字号、`ui.ButtonBase`、`.Shadow(`。数量超过基线则失败;清理后数量变少也会失败,提示把基线调低。`kit` 包和 `appui` 里的 `kit_*.go` 不计入。基线:全部为 0(2026-12-16 起步时颜色 16、圆角 53、字号 213、手拼按钮 27)。
2. **组件图。**`NEXTSHELL_SHOTS=<目录> go test -run TestKitGallery ./internal/appui` 把共用组件按明暗和六种主色渲染成 `kit-gallery.png`,改组件时对比前后。
3. **总览图。**`NEXTSHELL_OVERVIEW=<目录> go test -run TestOverviewSheet ./internal/appui` 产出硬规则 4 要求的 `overview-light.png` 和 `overview-dark.png`。
4. **验收。**改外观的提交附总览图;`kit/design_test.go` 的对比度检查保持通过。

## 6. 迁移计划

每一步单独提交、单独可回退。标「无」的步骤不改变任何像素。

| 步 | 内容 | 外观变化 |
|---|---|---|
| 0 | 配色退回原值,首页换皮,强调色跟随主色 | 已完成(2026-12-16,未提交) |
| 1 | 加圆角和字号档位常量;加第 5 节的三条测试并记基线 | 已完成(2026-12-16,未提交) |
| 2 | 散落的圆角和字号归并到档位 | 已完成(2026-12-16) |
| 3 | 手拼按钮换成组件库按钮(当时的 `kit_buttons.go`) | 已完成(2026-12-16) |
| 4 | 页面骨架统一:一种侧栏、一种页标题、一种卡片、一种浮层;颜色字面量归入 `design.go`(现 `kit/design.go`) | 已完成(2026-12-16):只有标签切换浮层的阴影并入命令面板那档 |
| 5 | 组件库移到独立的包 `internal/appui/kit`,功能代码通过 `kit.X` 取样式 | 已完成(2026-12-16),无 |
| 6 | 结构组件:标题条、页和面板工具栏、表头、详情栏、折叠分区、提示条、空状态、等待和失败、状态标记、计数、对话框尺寸,手写的副本全部换掉 | 已完成(2026-12-18):基本无;连接圆点统一为 8 像素,缺少密钥改为警告色图标,编辑器工具栏贴边 |
| 7 | 窗口和标签:设置、连接管理器、编辑器窗口去掉系统标题栏,改由视图画标题条;所有标签同高同样式;页底走 `a.page`;侧栏同宽 | 已完成(2026-12-18):副窗口顶部换成自画标题条,工作区标签改为与主标签条相同的顶线样式,工具和文档标签由 28 高变为 33 高 |
| 8 | 列表、菜单、状态和标记:主机树行高 32,分组标题、搜索框、同步状态、活动卡片、回收站页统一 | 已完成(2026-12-18):主机树行变高 2 像素,首页和面板的分组标题改为分区小标题,命令面板输入框带搜索图标,回收站页改为表格 |
| 9 | 对话框、表单和反馈:登录、首次连接、关闭标签等对话框换成 `kit.FormDialog` / `kit.Alert`;按钮顺序、回车规则、`⌘S`、字段校验、已保存密码、复制反馈、列表的键和菜单统一 | 已完成(2026-12-18):首次连接的主机指纹对话框回车改为「取消」;表单的问题改在字段下显示;禁用的主按钮一律灰色;批量绑定认证的认证方式改为下拉框;进程详情的表头与其他面板相同 |
| 10 | 用词:量词、状态词、确认框标题、主按钮,见第 7 节 | 只有文字变化 |

第 5 步放在最后:现有组件里有一部分依赖应用状态(如 `a.section`、`a.pane`),要先在第 3、4 步里理清,才能干净地拆包。

## 7. 用词

- **量词。**主机一律「个」:「3 个主机」「连接全部（4 个主机）」「已连接 2 个主机，1 个失败」;不用「台」。「这台设备」说的是本机,不是主机,保留。
- **状态词短,句子可以长。**连接的状态只有「连接中」「已连接」「已断开」「连接失败」(本地终端是「已退出」);标签、圆点的提示、侧栏、命令栏、提示条里的状态都用这几个词。描述一件事的句子可以说得更完整:「正在连接 web-1…」(等待页标题)、「连接已断开，文件操作不可用」「连接已断开，请重新连接后再保存」。监控里套接字的状态同样用「…中」:连接中、接入中、关闭中。
- **确认框的标题是问句**,以「？」结尾:「删除密钥「deploy」？」「清空回收站？」「关闭未保存的文件？」。说明写在正文里,标题不重复正文。按钮写动作本身(「删除密钥」「清空历史」),不写「确定」「是」。
- **主按钮是动词加对象**,对话框编辑的是哪种东西就写哪种:「保存主机」「保存文件夹」「保存代理」「保存凭据」「保存片段」「导入密钥」。对象不言自明、动词已经具体的保留原样:文件对话框的「创建」「应用」「发送」,编辑器的「保存」。
- **设备**指参与同步的这台机器:「这台设备」「其他设备」「更换设备」;不说「电脑」。本地空间的名称「本机」不变。
- **搜索**不说「过滤」(第 4 节);**复制**之后说「已复制<内容>」(第 4 节)。
- **界面已经说明的不再写。**标签、标题、按钮或旁边一句话已经说清的,不再加说明;怎么点、怎么用方向键也不写。偶尔有用的细节放进提示。
