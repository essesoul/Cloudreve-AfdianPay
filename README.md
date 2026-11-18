# Cloudreve-AfdianPay

使用 Go 实现的 Cloudreve V4 自定义支付协议与爱发电支付桥接服务。需要 Cloudreve **Pro** 的自定义支付渠道功能。

旧代码完整保存在 `codex/v3-archive` 分支（提交 `5ac9262`）。该分支按要求作为 V3 历史归档，master 使用 Go 重写；V3 与 V4 支付协议不兼容。

## 部署

推荐使用 Docker Compose：

```sh
cp .env.example .env
# 编辑 .env，填写下方四个必填配置
docker compose up -d --build
docker compose logs -f
```

| 环境变量 | 说明 | 默认值 |
| --- | --- | --- |
| `SITE_URL` | Cloudreve 主要站点 URL，与请求的 X-Cr-Site-Url 一致 | 必填 |
| `COMMUNICATION_KEY` | Cloudreve 自定义支付渠道的通信密钥 | 必填 |
| `USER_ID` | 爱发电创作者的 user_id | 必填 |
| `TOKEN` | 爱发电开发者后台的 API Token | 必填 |
| `PORT` | HTTP 监听端口 | `5000` |
| `DB_PATH` | bbolt 数据文件路径 | `data/orders.db` |

Compose 将 5000 端口绑定到本机，通过反向代理对外提供 HTTPS；容器端口固定为 5000。订单和通知任务保存在 `orders` 命名卷，升级时保留该卷。不要同时运行多个实例访问同一数据库。备份数据库前请停止服务。

也可以安装 Go 1.25 或以上版本后手动编译：

```sh
go build -trimpath -o cloudreve-afdianpay .
# 将配置注入进程环境；程序本身不读取 .env。
# Linux/macOS，使用可信的、符合 shell 语法的 .env 文件：
set -a
. ./.env
set +a
./cloudreve-afdianpay
```

Windows PowerShell 示例：

```powershell
$env:SITE_URL = 'https://cloudreve.example.com'
$env:COMMUNICATION_KEY = '你的通信密钥'
$env:USER_ID = '你的创作者 user_id'
$env:TOKEN = '你的 API Token'
go build -o cloudreve-afdianpay.exe .
./cloudreve-afdianpay.exe
```

## 后台配置

1. 在[爱发电开发者后台](https://ifdian.net/dashboard/dev)取得 user_id 和 API Token，启用自选金额发电。
2. 配置 Webhook URL 为 `https://pay.example.com/afdian`，将该路径反向代理到服务。空测试事件会被确认；真实订单事件按官方 RSA-SHA256 公钥验证，再主动查询 API。
3. 在 Cloudreve 管理后台的自定义支付渠道中，填写支付接口 `https://pay.example.com/order`，通信密钥与 `COMMUNICATION_KEY` 一致。
4. Cloudreve 货币设置为 `CNY`，订单金额至少为 5 元。付款后服务会向创建订单时的 `notify_url` 发送 GET 通知。

服务必须能够访问爱发电和 Cloudreve；Cloudreve 和爱发电也必须能够访问服务对应的接口。反向代理应保留 `/order` 路径与所有 `X-Cr-*` 请求头，不要改写请求正文。`notify_url` 必须与 `SITE_URL` 使用相同协议和主机（含端口）。`GET /healthz` 可用于存活检查。

## 支付与恢复行为

- `POST /order` 验证 `Authorization: Bearer Cr <signature>:<expiry>`；对路径、原始 JSON 正文及排序后的 `X-Cr-*` 请求头按 Cloudreve 规范计算 HMAC-SHA256。
- `GET /order?order_no=...&sign=...` 按路径验证查询签名，返回 `PAID` 或 `UNPAID`。订单接口的业务错误同样使用 HTTP 200，通过非零 `code` 表示。
- 付款链接通过 `custom_order_id` 关联订单，使用 `custom_price` 传递精确到分的金额。付款金额、成功状态及订单关联均以创作者 API 查询结果为准，不信任 Webhook 的关联字段。
- 重复创建相同订单不会覆盖支付状态；同号不同参数会被拒绝。一个爱发电交易号只能结算一个本地订单。
- 启动时及每分钟在有未支付订单时分页对账，补偿丢失的 Webhook。历史订单较多时，完整对账可能超过一分钟；页间间隔一秒。查询状态读取本地持久化结果，因此支付成功到状态更新可能有对账延迟。
- 回调传输失败、非 200 或无效响应按 5 秒起的指数退避重试，最高间隔 30 分钟；重启后继续。`code: 0` 标记完成；非零 `code` 同时包含 `error` 或 `msg` 时按 Cloudreve 文档停止重试并记录日志。请排除拒绝原因后人工处理这类订单。
- 只接受 CNY，不再使用旧版的自动汇率换算。旧 Python SQLite 数据文件不能直接导入；切换前请让旧服务处理完已有订单，保留旧数据库备份。

## 开发验证

```sh
go test -v ./...
go vet ./...
```

测试使用本地 HTTP 模拟 Cloudreve 回调和爱发电 API，无需真实凭据，不会产生扣款。覆盖签名及篡改、金额校验、幂等、交易防重用、重启恢复、Webhook API 核验、分页对账和回调退避。

开发约束、研究笔记、工具及临时文件放在 `.agent/`，该目录整体由 Git 和 Docker 构建上下文忽略。`.env` 和本地数据目录也不会提交。

## 协议参考

- [Cloudreve 自定义支付渠道](https://docs.cloudreve.org/zh/payment/custom)
- [爱发电开发者功能汇总](https://ifdian.net/p/010ff078177211eca44f52540025c377)
- [爱发电 Webhook 与 API 文档](https://ifdian.net/p/9c65d9cc617011ed81c352540025c377)

## License

[MIT](LICENSE)
