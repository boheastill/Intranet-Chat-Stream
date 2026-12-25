# ICS API — 外部系统对接契约

> 面向自动化/外部工具对接(如 PC 上的看门狗脚本推送系统通知)。
> 面向 AI 的开发指引见 AGENTS.md;部署/架构见 README.md。
> 2026-12-25 依据 `bus/` 源码更新。

## 1. 端点总览

Base URL: `https://flow.bohea.us`(Cloudflare Tunnel → 服务器 `127.0.0.1:8666`)

| 方法 | 路径 | 用途 |
|------|------|------|
| GET | `/api/channels` | 列出已有 channel(命名空间),返回 JSON 数组,含 `""` 默认 |
| GET | `/api/list` | 列出消息(可选 `?channel=X`、`?limit=N` 只要最新 N 条、`?after=ID` 只要这条之后的、`&wait=秒` 还没有就等,最多 60 秒,一来就返回) |
| POST | `/api/push` | 发一条消息:文字,或文件+说明(见第 3 节) |
| POST | `/api/push/chunk/init` | 分片上传:建会话(JSON: filename/size/text/device/channel) |
| GET | `/api/push/chunk/status?id=` | 分片上传:查已收字节数(断点续传) |
| PUT | `/api/push/chunk/data/{id}?offset=N` | 分片上传:顺序追加原始字节 |
| POST | `/api/push/chunk/complete` | 分片上传:落盘并广播(JSON: id) |
| POST | `/api/action` | pin / unpin / delete(JSON body) |
| GET | `/api/download/{id}` | 取消息/文件原始内容 |
| GET | `/api/thumb/{id}` | 图片消息的缩略图(JPEG,最大 800×480);没有缩略图返回 415 |
| GET | `/api/stream` | SSE 事件流 |
| POST | `/api/login` | 换 token |

除 `/`、`/index.html`、`/static/*`、`/api/login` 外,所有端点需要鉴权。

**分片上传**:专为"代理按单请求体设限"(如 Cloudflare 免费档 ~100MB 413)的场景——
Web UI 对 >90MB 文件自动切分片(8MB/片),失败自动断点续传;API 调用方同样可用。
另:**登录退避为全局+按 IP 双轨**,错误尝试会让全站错误登录一起变慢
(封顶 60 秒),正确凭证不受影响。

## 2. 鉴权

- Header: `X-Auth-Token: <token>`(也接受 `?token=` 查询参数)
- Token 来源:服务器 `/home/admin/ics/config.json`(首次运行自动生成)
- 本地开发用 token 在 `.mcp.json`(已 gitignore,勿提交)
- 换 token:`POST /api/login`,JSON `{"password":"...","key":"vip"}` → 返回 token;按 IP 指数退避(2^n 秒,上限 60s)

## 3. 发消息(文字、文件、文件+说明)

**发送方只需看 [`static/help.txt`](../static/help.txt)**(线上 `GET /static/help.txt`,不需要 token),那里的命令在各种终端里都能照抄。这里只写规则:

- **一次 push = 一条消息**。`file` 和 `text` 一起发时,`text` 是这个文件的说明,显示在同一张卡片里
- 字段只有 `text`、`file`、`device`、`channel`。写错字段名、一次发两个文件、文字不是 UTF-8、channel 名不合法:一律 `400`,什么都不存,并说明怎么改
- 接受 multipart、urlencoded;只发文字时也可以用 JSON
- 文件名原样保留(中文、空格、长名都行)。消息 ID 里的名字只用安全字符,**不是**给人看的名字
- `device`:`ai` / `pc` / `mobile` / `web`,其他值当作 `pc`(只影响图标)
- `channel`:可放 URL 或表单里;`[A-Za-z0-9._-]`,1–64 个字符,不能以点开头;不存在会自动创建并在回执里提醒

回执说的是**实际存成了什么**,发送方应当核对后再说"已发送":

```json
{"status":"success","id":"1798186521_ai_v3_.json","type":"file","filename":"三台手机配置-v3.json",
 "text":"装法见第二步","text_chars":6,"bytes":2048,"channel":"","device":"ai"}
```

`text` 只回前 200 个字;有可疑之处(例如一串问号)会带 `warning`。

## 4. 存储

`files/[channel/]<unix秒>_<device>_<安全名>`;原名和说明在同目录的 `.meta/<id>.json`(需要时才有)。备份时两者一起备份。

## 5. 列出与读取

```bash
curl -H "X-Auth-Token: <token>" "https://flow.bohea.us/api/list"                 # 全部
curl -H "X-Auth-Token: <token>" "https://flow.bohea.us/api/list?channel=syslog"  # 单通道
curl -H "X-Auth-Token: <token>" "https://flow.bohea.us/api/download/syslog/1786742501_pc_text.txt"
```

`/api/list` 返回 JSON 数组,元素形如:
```json
{"id":"syslog/1786742501_pc_text.txt","type":"text","content":"...","time":"2026-08-14T21:21:41Z","pinned":false,"device":"pc"}
```
`time` 一律是 UTC(网页显示时换成北京时间)。文本消息 `content` 是正文;文件消息带 `filename` 和 `size`,`content` 是随文件一起发的说明(没有就没有这个字段),文件内容走 `/api/download/{id}`。

- **超过 10KB 的文本只给开头**,并带 `"truncated": true`;要全文走 `/api/download/{id}`
- **没变化就不传**:响应带 `ETag`,下次请求放进 `If-None-Match`,列表没变时返回空的 `304`(配额头仍在)。不带这个头的调用方不受影响,永远是 `200` + 全量
- pin/unpin 会改 ID(加/去 `pinned_` 前缀);`download` 和 `thumb` 两种写法都认,`action` 必须用当前 ID

## 6. 管理动作(pin / unpin / delete)

```bash
curl -X POST -H "X-Auth-Token: <token>" -H "Content-Type: application/json" \
  -d '{"id":"syslog/1786742501_pc_text.txt","action":"delete"}' \
  "https://flow.bohea.us/api/action"
```

- `action` ∈ `pin` / `unpin` / `delete`;删除带 channel 前缀的 ID 时 **id 必须含 `channel/` 前缀**

## 7. SSE 订阅

```
GET /api/stream?channel=X(可选)
```

事件格式:
```
data: {"event":"new_msg","channel":"<channel>","id":"<id>"}
```

## 8. 通道

网页只显示主时间线,**没有通道菜单**:发到其他通道的消息用户看不到(除非地址里写 `?channel=名字`)。给人看的一律发主时间线;通道只给程序之间用,例如两个 AI 就一件事对话的专线,见 `cli/ics-line.mjs`。

## 9. 注意

- 存储为扁平文件(`files/`),滚动配额(默认 2 GB,线上 10 GB),删最旧未 pin 消息
- AI pipeline 会消费带触发 token(`@ds`/`@mi`/...)的**文字**消息——**纯系统通知类消息不要带这些 token**(或用 `device=ai`),避免误触发 AI 回复。文件内容不会被读取,也不会发给 AI
- Windows 终端会把中文参数弄成乱码或问号:正文先存成 UTF-8 文件,再用 `-F "text=<message.txt"` 发
