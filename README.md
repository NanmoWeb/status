# 南苑银杏 服务状态（status.nymf.top）

`nymf.top` 各服务的状态页：Go 单二进制，标准库实现，无第三方依赖。

- 每 60 秒并发探测 `config.json` 中的目标，判定 正常 / 响应缓慢（超过 `slow_ms`）/ 异常（非预期状态码或网络错误）
- 按天汇总可用率与平均耗时，默认保留 90 天；状态翻转记入「近期状态变化」
- 页面与主站同一套视觉变量：浅色纸面底、银杏金识别线、深浅色零闪烁、不使用 emoji
- 安全头：CSP 全部 `'self'`（无内联脚本样式）、基础头由 Nginx 提供，本地直连时自补

## 运行

```bash
go build -o status-server .
./status-server -config /opt/status/config.json
```

`config.json` 中的 `data_dir` / `web_dir` 为相对路径时，按配置文件所在目录解析。

| 接口 | 说明 |
|---|---|
| `GET /` | 状态页 |
| `GET /api/status` | 页面数据：总体状态、各服务当前状态、逐日汇总、事件、探测参数 |
| `GET /api/version` | 页面与服务端指纹（与 Ginkgo 同结构） |
| `GET /api/health` | 存活检查 |

## 部署（47）

- 目录 `/opt/status/`：`status-server`、`config.json`、`web/`、`data/`
- systemd 单元 `nanmo-status.service`（`WorkingDirectory=/opt/status`，`Restart=always`）
- Nginx：`/usr/local/openresty/nginx/conf/nymf.conf` 的 `status.nymf.top` 段反代到 `127.0.0.1:8092`

## 数据文件

`data/state.json`：目标当前状态与逐日 `{up, total, ms_sum}`，另保留最近 60 条状态变化事件。写入用临时文件 + 改名，文件损坏时改名 `.broken` 后重新开始。
