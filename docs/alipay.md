# 支付宝直连商户接入

[快速开始](../README.md) · [完整交易模型](payment-models.md) · [通知与事件](events.md)

本文以普通公钥和沙箱为例，使用 RSA2 和人民币交易。配置生产网关、证书模式及轮换请看[环境与证书配置](alipay-certificates.md)。代商户发起交易请看[服务商接入指南](alipay-isv.md)。各产品需要相应权限。SDK 不自动重试。当前仅通过离线测试，尚未用真实商户验证端到端交易。

## 版本选择

```go
// 兼容现有应用，也可以显式使用 alipay.NewWithProtocol(cfg, alipay.V2)。
client, err := alipay.New(cfg)
```

要独立测试 V3，将构造语句换为 `client, err := alipay.NewWithProtocol(cfg, alipay.V3)`。`Config` 的四个字段不变。未知协议直接报错。每个客户端的协议在构造时固定。

| 业务 | 调用 | 默认 V2 | 选用 V3 后 |
| --- | --- | --- | --- |
| 电脑网站支付 | `Create` 或 `Start` | `alipay.trade.page.pay` | 仍为 V2 |
| 手机网站支付 | `StartWAP` | `alipay.trade.wap.pay` | 仍为 V2 |
| App 支付 | `StartApp` | `alipay.trade.app.pay` | 仍为 V2 |
| 当面付二维码 | `StartQR` | `alipay.trade.precreate` | `POST /v3/alipay/trade/precreate` |
| [当面付付款码](alipay-barcode.md) | `PayBarcode` | `alipay.trade.pay` | `POST /v3/alipay/trade/pay` |
| 交易查询 | `Query` 或 `Lookup` | `alipay.trade.query` | `POST /v3/alipay/trade/query` |
| 关闭未付交易 | `Close` | `alipay.trade.close` | `POST /v3/alipay/trade/close` |
| [撤销结果不明的交易](alipay-barcode.md) | `Cancel` | `alipay.trade.cancel` | `POST /v3/alipay/trade/cancel` |
| 退款 | `Refund` | `alipay.trade.refund` | `POST /v3/alipay/trade/refund` |
| 查询单笔退款 | `LookupRefund` | `alipay.trade.fastpay.refund.query` | `POST /v3/alipay/trade/fastpay/refund/query` |
| [账单下载与对账](alipay-bills.md) | `DownloadBill` 或 `DownloadBillFile` | `alipay.data.dataservice.bill.downloadurl.query` | `GET /v3/alipay/data/dataservice/bill/downloadurl/query` |
| 交易异步通知 | `VerifyEvents` | 交易 POST 表单 | 仍为交易表单 |
| 应用网关消息 | `Messages().VerifyEvents` | 标准 1.1 消息表单 | 仍为标准 1.1 消息 |

[官方 Java SDK](https://github.com/alipay/alipay-sdk-java-all)与[官方 PHP SDK](https://github.com/alipay/alipay-sdk-php-all)分别提供 V2 和 V3。表单里的 `version=1.0`、应用消息的 `version=1.1` 和 Go 依赖的主版本号用途不同。例如 [smartwalle/alipay](https://github.com/smartwalle/alipay/blob/master/alipay.go) 的 Go 模块路径含 `/v3`，也能使用表单协议。页面和 App 调起方式参照 [GoPay 的版本说明](https://github.com/go-pay/gopay/blob/main/doc/alipay_v3.md#L121-L187)。

- **V2** 默认使用 `https://openapi-sandbox.dl.alipaydev.com/gateway.do`。请求先签名后编码，服务端原样验证业务响应节点。对照 [PHP 表单实现](https://github.com/alipay/alipay-sdk-php-all/blob/master/v2/aop/AopClient.php)。
- **V3** 发送 JSON，通过 `Authorization` 签名。响应验证时间戳、随机串及原始正文。PayKoi 对同步响应使用五分钟时钟偏差上限，部署机器应保持时钟同步。该上限不用于延迟投递的异步通知。对照 [Java 签验签](https://github.com/alipay/alipay-sdk-java-all/blob/master/v3/src/main/java/com/alipay/v3/util/AlipayConfigUtil.java#L108-L177)和 [PHP 交易 API](https://github.com/alipay/alipay-sdk-php-all/blob/master/v3/docs/Api/AlipayTradeApi.md)。
- **沙箱地址待实测**　[GoPay V3](https://github.com/go-pay/gopay/blob/main/alipay/v3/constant.go#L12-L36) 与[官方 PHP V3 配置](https://github.com/alipay/alipay-sdk-php-all/blob/master/v3/src/Configuration.php#L460-L474)列出的沙箱主机和协议不同。PayKoi 采用前者的 HTTPS 主机，在其后直接拼接 `/v3/...`。不自动改用 HTTP、其他协议或生产环境。接口不可用时先确认原请求是否生效，避免重复写入。

## 下单和确认

```go
order := paykoi.CreateRequest{
    OrderID: orderID, Subject: "测试订单",
    Amount: paykoi.Amount{Currency: paykoi.CNY, Minor: 100},
    NotifyURL: notifyURL,
}
session, err := client.Start(ctx, paykoi.StartRequest{Order: order})
if err != nil {
    return err
}
```

`OrderID` 是这笔支付的商户单号，当前使用 1 至 64 位字母、数字或下划线。金额以分计。可选过期时间精确到秒，距发起时间为 1 分钟至 15 天。先绑定商户和订单快照，再调用接口。同一支付重试沿用原单号，`IdempotencyKey` 留空。

| 入口 | `session.Next` 具体类型 | 使用方式 |
| --- | --- | --- |
| `Start`、`StartWAP` | `paykoi.Redirect` | 浏览器跳转至 `URL`。可配置 `ReturnURL` 展示进度 |
| `StartApp` | `alipay.AppOrder` | 原样传递 `OrderString` 给相同环境的移动 SDK。不要传 `ReturnURL` |
| `StartQR` | `paykoi.QRCode` | 将 `Content` 编码为二维码展示。不要传 `ReturnURL`。会话过期时间取订单期限与[二维码两小时上限](https://github.com/alipay/alipay-sdk-java-all/blob/master/v2/src/main/java/com/alipay/api/domain/AlipayTradePrecreateModel.java#L145-L149)中较早者 |

前三种入口在本地签名。`StartQR` 会直接请求支付宝，V2 的 `notify_url` 为公共表单参数，V3 放在 [JSON 业务对象](https://github.com/alipay/alipay-sdk-java-all/blob/master/v3/src/main/java/com/alipay/v3/model/AlipayTradePrecreateModel.java)中。客户端调起结果、浏览器回跳和二维码生成均不能确认支付。

```go
p, err := client.Lookup(ctx, session.Ref)
if err != nil {
    return err
}
if p.State != paykoi.PaymentPaid || p.Ref.OrderID != order.OrderID ||
    p.Ref.TradeID == "" || p.Amount != order.Amount {
    return errors.New("尚未确认这笔收款")
}
// 继续核对账号、历史退款和业务订单，在事务中按交易流水去重。
```

- `OrderID` 对应 `out_trade_no`，`TradeID` 对应 `trade_no`，至少提供其一。两者同时提供时一并核对。退款、关单或撤销同时传入两者会先查询关联，再按支付宝交易号发起操作。`PaymentID` 留空。
- [查单](https://aipay.alipay.com/docs/vibe-pay/ai-web-app-payment-qianyi/api-list/alipay-trade-query.html)结果缺少交易号时，仅允许按商户单号查到的待付款快照。`TRADE_CLOSED` 可能涉及全退，`Lookup` 保留原始状态并返回 `PaymentUnknown`。`additional_status=SELLER_NOT_RECEIVED` 也要核对，不能发货。
- `PaidAt` 使用交易通知或付款码支付响应中的买家付款时间 `gmt_payment`。查单的 `send_pay_date` 是打款给卖家的时间，独立存入 `SellerReceivedAt`。所有返回时间统一为 UTC，未提供的时间保留 `nil`。
- 已认证的接口拒绝可用 `errors.As` 提取 `*alipay.APIError`。网络超时、签名失败、账号或订单不符均不提供可信的成功结论。遇到未知状态先查证。

## 关单和退款

仅对未付交易执行 `client.Close(ctx, paykoi.CloseRequest{Ref: ref})`。关单与付款并发时复查原交易。关单不会自动转为退款。

付款码收款超时后先按原单查证。若仍无法确定结果，商户可以显式调用 [`Cancel`](alipay-barcode.md)。这项操作可能退回已经扣除的款项。已知支付成功且要退货时，使用下面的退款流程。

```go
ref := paykoi.RefundRef{
    Payment: paykoi.PaymentRef{OrderID: order.OrderID},
    RequestID: refundRequestID,
}
result, err := client.Refund(ctx, paykoi.RefundRequest{
    Ref: ref, OriginalAmount: &order.Amount,
    Amount: paykoi.Amount{Currency: paykoi.CNY, Minor: 10},
    Reason: "部分退款",
})
```

1. 先保存原支付、退款请求号、金额和参数，原子预留可退额度。`OriginalAmount` 仅用于本地上限检查。保留 `NotifyURL`、`IdempotencyKey`、`CaptureID` 和 `RefundID` 为空。
2. 同一退款重试复用 `RequestID`，新一笔部分退款用新号。[退款响应](https://aipay.alipay.com/docs/vibe-pay/ai-web-app-payment-qianyi/api-list/alipay-trade-refund.html)的 `fund_change=Y` 才能确认本次资金变化，`N` 或缺省需要查退。即使接口返回错误，也要保留可能已经发出的请求。
3. `result.RefundedTotal` 是累计值。例如先退 30 元再退 20 元，第二次累计 50 元。`result.Amount` 此时为空。应用不能把 50 元再次入账。
4. 用 `detail, err := client.LookupRefund(ctx, ref)` 查询单笔。根据[支付宝查退说明](https://aipay.alipay.com/docs/vibe-pay/ai-web-app-payment-qianyi/api-list/alipay-trade-fastpay-refund-query.html)，发起后建议至少间隔 10 秒再查。应用仅在无错误、`detail.State == paykoi.OperationSucceeded`、单笔金额非空且与请求一致时确认该笔退款。过早查询信息不全时继续核对。

## 两个通知端点

应用分别绑定交易通知验证器 `client` 和应用网关验证器 `client.Messages()`。两者都实现 `paykoi.EventVerifier`。端点按受信任配置选择，不能根据未验证的正文选择账号。

```go
func receive(verifier paykoi.EventVerifier, save func(context.Context, []paykoi.Event) error) http.HandlerFunc {
    return func(w http.ResponseWriter, r *http.Request) {
        body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
        if err != nil {
            http.Error(w, "fail", http.StatusBadRequest)
            return
        }
        batch, err := verifier.VerifyEvents(r.Context(), paykoi.WebhookInput{
            Method: r.Method, RequestURI: r.RequestURI, Header: r.Header,
            Body: body, ReceivedAt: time.Now(),
        })
        if err != nil {
            http.Error(w, "fail", http.StatusBadRequest)
            return
        }
        if err := save(r.Context(), batch.Events); err != nil {
            http.Error(w, "fail", http.StatusServiceUnavailable)
            return
        }
        w.Header().Set("Content-Type", batch.Ack.ContentType)
        w.WriteHeader(batch.Ack.StatusCode)
        _, _ = w.Write(batch.Ack.Body)
    }
}
```

`save` 由应用实现，负责可靠持久化、按账号及事件号去重和后续处理。不要将接收到通知等同于履约。应用需自行配置可达的公网通知地址。

| 事件 | 应用职责 |
| --- | --- |
| `paykoi.PaymentChanged` | 按交易号与主动查单去重，校验金额、币种与账号。已付后的 `TRADE_FINISHED` 不再发货 |
| `paykoi.RefundChanged` | 按原支付及 `out_biz_no` 查退。通知仅有累计金额时不推算单笔 |
| `paykoi.SubscriptionChanged` | 按订阅编号处理生效、续期、变更、到期取消等。只记录合同变化，关联的支付单独核对 |
| `paykoi.Unresolved` | 可靠保存并安排核对。包含疑似分账、信息不足、未支持的类型或版本 |

交易回调使用[支付宝交易通知](https://aipay.alipay.com/docs/vibe-pay/ai-web-app-payment-qianyi/api-list/async-notify-verify.html)格式，要求商家和应用匹配。`VerifyNotify` 保留旧调用方式，对退款、分账和其他非支付事件返回错误。仅有 `TRADE_CLOSED` 时旧接口保持 `StatusClosed`。新接入优先使用 `VerifyEvents`。

应用网关已按[标准消息验签规则](https://aipay.alipay.com/docs/agent-pay/payment-notify.html)和[订阅变更定义](https://aipay.alipay.com/docs/subscribe/api-list/individual-group-seat/subscription-changed.html)处理 `alipay.trade.subscription.changed` 的 1.1 表单。需在支付宝侧配置对应产品和消息。当前只接收变更通知，不创建订阅、不发起代扣。其他消息即使验签成功也不自动执行资金操作。

## 沙箱验收清单

- 先用默认 V2 跑[本地示例](../examples/alipay/main.go)，查验 1 元支付、0.10 元部分退款、原请求号重试和单笔查退。在另一笔未付交易上验证关单。
- 再用 `ALIPAY_PROTOCOL=v3` 重启并生成新订单，记录所选协议、接口、错误码和脱敏结果。不要对状态未知的写操作更换协议重发。
- 按已开通的产品分别测试 WAP、移动 SDK 和二维码。验证真实回调、重复投递、延迟查单及原交易全退。示例仅监听本地回环地址，不接收公网回调。
- 单独验证应用网关消息，检查商户所属关系、订阅编号、变更时间、周期末取消及重复投递。账户私钥、完整签名串、买家信息与原始回调均不应写入日志或版本库。
