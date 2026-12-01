# Agent 与手机的文件收发指南

## 按场景选择

| 需要完成的事 | 已实现的方式 | 文件到哪里 |
| --- | --- | --- |
| 普通 Maker 用户在 iPhone 或 Android 双向传通用文件 | Maker 用户菜单 → **网页收发文件** | 手机系统下载目录，或任务的 `input/web-files/` |
| 手机和远程 Agent 双向传原件，需要手机端保存位置回执 | 手机上的 Pinky + 加密文件中继 | iPhone「文件」里的 Pinky 目录、iPhone「照片」（视频）、Android `Downloads/Pinky`，或 Agent 指定目录 |
| 已连接桌面 Pinky 的 Android 批量拉取或推送文件、目录 | `phone_files` 的 `list` / `pull` / `push` | 手机 `/sdcard/Pinky` 与电脑 `<data>/files/<phone id>/` |
| 从桌面 Pinky 给 iPhone 上的聊天或编辑 App 粘贴一张图 | `phone_files { action: "clipboard" }` | iPhone 剪贴板，由用户或 Agent 在目标 App 粘贴 |
| 从桌面 Pinky 把一张图片送到 iPhone「照片」 | `phone_files { action: "push" }` | iPhone「照片」的最近项目 |
| 远程 Agent 把文件交给桌面 Pinky 暂存 | `phone_files { action: "upload" }` | 电脑 `<data>/files/<phone id>/`，再执行设备侧操作 |

## 1. Maker 网页收发（普通用户入口）

在手机浏览器登录 Maker，点右上角用户名 → **网页收发文件**。连接设备页也有入口。Agent 可以给用户 `/web-files?job=<任务 ID>`，登录后会回到该任务。全程用同一个 Maker 账号，无需手机配对、USB 或原生 App。

- **Agent → 手机。** 把交付件写入任务的 `output/`。Maker 取回产出后，用户选择任务并点击文件名下载。iPhone 用户可在 Safari 下载列表或「文件」App 的「下载」里查找。需要照片库里的副本时，可根据系统提供的分享操作手动保存。Agent 能确认服务器已有可下载文件，实际保存由浏览器和用户完成。
- **手机 → Agent。** 先选已有任务，再从系统选择器上传原件。文件完整写入后出现在 `input/web-files/`，Agent 在任务下次执行时读取。上传可在任务运行时完成，已经启动的沙箱使用当次执行开始时导入的输入。上传本身不会启动任务。
- **边界。** 任意文件类型，每次上传一个，单文件 200 MiB，每任务最多 100 个网页上传件、合计 1 GiB。文件保存在任务卷里，重名添加序号。下载使用附件响应，以任务所有者的登录会话授权。

实现和测试在 Maker 仓库的 `public/web-files.*`、`src/web-files.js`、`src/web-files.test.mjs`。已部署网页和用户菜单入口。已验证移动尺寸 Chromium 的 MP4、ZIP 双向传输及文件名、字节一致性，也验证了任务沙箱导入和跨账号隔离。iPhone Safari 真机保存仍待验证。

## 2. Pinky 原生加密文件中继

手机端打开 **设置 › 文件传输**，使用系统选择器发送原件，或者接收文件。传输使用独立的 `pinky-files` MCP 和 HTTPS 中继，两端校验大小和 SHA-256。每个文件单独传输，单文件上限 1 GiB。中继保留期为 24 小时，文件被确认领取、取消或到期后清理。手机端在前台操作，暂未实现后台唤醒和字节级续传。

- **Maker 托管。** 在 Maker「连接设备」中，对账号名下已登记的手机点「启用文件传输」，将下载的配对文件导入手机 Pinky。导入后删掉下载目录里的副本。登记完成后，手机直接连中继，电脑可以离线。Maker 的 `browse` 任务通过 `node "$OVM_BROWSE/phone-files.mjs" devices` 查设备，使用 `send`、`request`、`list`、`receive`、`status`、`cancel` 传输。前序任务的原件先从 `/workspace/refs/` 复制到当前任务的 `work/`。回收的文件进入 `work/phone-files/`。
- **独立部署。** 用 `pinky-files init` 生成中继配置和两端凭证，在 Agent 实际能读取原件的机器上运行 `pinky-files mcp -enrollment …`。Agent 用 `phone_file_send` 发出文件，用 `phone_file_request` 请求手机选择原件，再用 `phone_file_list` 查找、`phone_file_receive` 保存到新的绝对路径。手机也可主动发起发送。
- **手机保存位置。** iPhone 选择「保存到 Pinky」后，原件在「文件 › 我的 iPhone › Pinky」。视频可以选择「将视频存入『照片』」，等 `state=delivered` 且 `delivery.location=ios-photos` 再报告已入相册。`ready` 表示等待领取。Android 收件默认保存到 `Downloads/Pinky`，还可用系统文件选择器导出副本。

Android 15 模拟器已用系统选择器和 MCP 做过 ZIP 往返并比对 SHA-256。Maker 托管中继已部署，iPhone 已完成未签名构建，签名安装和真机「照片」交付待验证。部署、配对与回执详见 [System file transfer](file-transfer.md) 和 Maker 仓库的 `docs/PINKY-FILES.md`。

## 3. 桌面 Pinky 的文件目录、剪贴板和直连 HTTP

这些操作走桌面 Pinky 的 `phone_files`，需要先用 `phone_connect` 获得设备会话。`push` 和 `clipboard` 走 **Files** 授权。先调用 `list` 获取电脑端目录，Agent 能访问该目录时可以直接把文件写进去。

- **Android 目录同步。** `pull` 从 `/sdcard/Pinky` 拉到电脑目录，`push` 走相反方向。可指定相对路径或目录，按文件大小和修改时间跳过相同项。写入后，图片可在图库和照片选择器中选取。原生中继的 `Downloads/Pinky` 是另一处目录。
- **iPhone 剪贴板。** `clipboard` 一次写入一张图片，上限 25 MiB，支持 JPEG、PNG、GIF、WebP、BMP、HEIC，之后在目标 App 粘贴。这个操作只完成写入剪贴板。普通文字输入用到的剪贴板与这项功能也各有用途。
- **iPhone 图片直送「照片」。** `push` 在相应 iOS 驱动可用时，通过临时 HTTP 地址把图片送到 Safari，再由流程保存到「照片」。先尝试 CoreDevice IPv6 隧道，失败后尝试电脑的局域网 IPv4。走局域网时手机需能访问该电脑，Windows 防火墙需放行 Pinky。单图上限 50 MiB，WebP 和 BMP 会转换为 PNG。该路径只处理图片，iPhone 端的通用文件拉取走网页或原生中继。
- **远程 Agent 暂存。** `upload` 可在 MCP 调用中带 Base64（解码后最多 10 MB），或在 HTTP MCP 下申请一次性链接，用原始请求体 `PUT` / `POST` 上传（200 MB，10 分钟有效，会话结束即失效）。写入电脑后，可再 `push`、`clipboard`，或在安装开发包的场景调用 `phone_app`。
- **导出 Pinky 产生的文件。** `phone_observe { save: "capture.png" }` 导出截图，`phone_release { export: true }` 导出任务报告及获准的录像。本地 Agent 读电脑目录，远程 Agent 使用一次性下载链接。此入口交付 Pinky 产生的文件。

参数、作用域和错误见 [Pinky MCP reference](../mcp.md#phone_files)。

## 4. Maker 内已有的文件流转

| 场景 | 入口和文件位置 |
| --- | --- |
| 给新任务或后续指令带素材 | 建任务或补充指令时附文件，按任务类型校验素材，写入 `input/` 并生成素材清单。通用文件可以用「网页收发文件」。 |
| 浏览或打包任务文件 | 任务详情的「文件」可预览或单独下载 `input/`、`work/`、`output/` 中的文件，也可打包 ZIP。沙箱文件在阶段同步后出现。 |
| 把前序任务产出交给下游任务 | 新任务引用前序任务，沙箱从 `/workspace/refs/<任务 ID>/` 读取同步过的产出，可再将所需原件复制到该任务的 `output/` 交付。 |
| 跨任务保存或共享素材 | 配置 Seafile 后，Maker「资料库」支持网页上传、下载和管理，任务需要的 `shared/` 内容同步到 `/workspace/library/`。 |
| 外部 Agent 读 Maker 产出 | Maker MCP / REST 提供任务产出和文件清单，以及有时效的签名下载链接。公开分享则通过任务的「分享」入口，只公开受支持的产出和说明。 |
| Agent 向配对 Chrome 网页的文件框交付素材 | `browser.mjs upload` 将素材经 Maker 临时传给扩展，扩展填到目标页面的文件上传框。需要配对 Chrome 和目标站授权，文件交给目标网页。 |

接口和权限细节见 Maker 仓库的 `README.md` 和 `docs/PRODUCT.md`。
