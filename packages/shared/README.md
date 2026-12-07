> 内部包（workspace）：**不单独发布到 npm**。对外只发布 `@jixo/devices`（见仓库根 README 的 `pnpm bundle`）。

# @gaubee/devices-shared

agent 与 relay 共用的隧道线格式、类型与工具函数。

> 当前随仓库分发，未发布到公共 npm registry；作为 monorepo 内部依赖使用。

## 安装

```json
{
  "dependencies": {
    "@gaubee/devices-shared": "workspace:*"
  }
}
```

## 帧格式

```
[1B type][4B streamId BE][4B payloadLength BE][payload]   // 9 字节头，自定界
```

| type | 名称 | 方向 | payload |
| ---: | --- | --- | --- |
| 1 | `Open` | relay → agent | 原始 HTTP 请求头（含结尾空行），latin1 |
| 2 | `Data` | 双向 | 原始字节 |
| 3 | `End` | 双向 | 空；发送方不再发 DATA（半关闭） |
| 4 | `Close` | 双向 | 空；结束 stream |
| 5 | `Error` | 双向 | UTF-8 错误文本（仅日志用） |

## 最小示例

```ts
import { encodeFrame, FrameDecoder, FrameType } from '@gaubee/devices-shared';

const head = Buffer.from('GET / HTTP/1.1\r\nHost: 127.0.0.1:8080\r\n\r\n', 'latin1');
const bytes = encodeFrame(FrameType.Open, 1, head);

const decoder = new FrameDecoder();
for (const frame of decoder.push(bytes)) {
  console.log(frame.type, frame.streamId, frame.payload.length);
}
```

## 导出概览

- `protocol`：`TUNNEL_HEADER_SIZE`、`FrameType`、`TunnelFrame`、`MAX_STREAM_BUFFER`（16 MiB）、`MAX_HEAD_SIZE`（64 KiB）、`encodeFrame`、`FrameDecoder`（增量解析，容忍 WebSocket 分片）。
- `types`：`DeviceRecord`、`PublicDevice`、`EnrollRequest` / `EnrollResponse`、`AgentHello`、`AgentConfigFile`、`PersistedState`、`ApiError` 等。
- `util`：`randomToken`、`sha256hex`、`hmacSign` / `hmacVerify`、`randomCode` / `normalizeCode` / `formatCode`、`slugify` / `makeSlug`、`hashPassword` / `verifyPassword`、`hostnameFromHostHeader`、`isValidSlug`、`DEFAULT_RESERVED_SLUGS`。

帧在真实链路上的使用方式、背压与鉴权约定见 [docs/design.md](../../docs/design.md)。