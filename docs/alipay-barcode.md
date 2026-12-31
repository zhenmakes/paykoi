# 支付宝付款码支付与交易撤销

[直连商户](alipay.md) · [服务商代调用](alipay-isv.md) · [公共接口](../instore.go) · [查单示例](../examples/alipaybarcode/flow.go)

商家展示订单二维码、顾客扫码时用 `StartQR`。**顾客出示付款码、收银员扫码时用 `PayBarcode`**。一次调用就可能扣款，先在本地保存订单号、收款账户和应收金额，防止收银台重复提交。以下示例中的 `client` 可以是直连客户端或经 `isv.Merchant` 核验的商家客户端。

## 提交付款码

```go
order := paykoi.CreateRequest{
    OrderID: orderID, Subject: "门店收款",
    Amount: paykoi.Amount{Currency: paykoi.CNY, Minor: 1001},
}
sale, err := client.PayBarcode(ctx, paykoi.BarcodeRequest{
    Order: order, AuthCode: scannedCode,
    StoreID: storeID, TerminalID: terminalID, OperatorID: operatorID,
})
```

- `scannedCode` 是扫码设备本次读取的数字串。当前按[支付宝付款码规则](https://github.com/alipay/alipay-sdk-java-all/blob/master/v2/src/main/java/com/alipay/api/domain/AlipayTradePayModel.java#L39-L47)接受 25 至 30 开头的 16 至 24 位数字。付款码只在请求正文中传递。请关闭请求体日志，避免把它写入订单、链路追踪、异常上报或重试队列。`BarcodeRequest` 默认格式化时隐藏内容，JSON 序列化跳过 `AuthCode`。
- [门店、设备、操作员编号](https://developer.alibaba.com/docs/doc.htm?articleId=850&docType=4&treeId=180)可省略，长度上限分别为 32、32、28 个字符。`ExpiresAt` 沿用直连下单规则。可传 `NotifyURL`，收银端仍需根据同步结果和查单判断收款。`ReturnURL` 和 `IdempotencyKey` 留空。
- SDK 只处理普通当面付，使用 `scene=bar_code` 和 `product_code=FACE_TO_FACE_PAYMENT`。V2 调用 `alipay.trade.pay`，V3 调用 `POST /v3/alipay/trade/pay`。参见[Java V3 请求模型](https://github.com/alipay/alipay-sdk-java-all/blob/master/v3/src/main/java/com/alipay/v3/model/AlipayTradePayModel.java)与 [PHP 交易接口](https://github.com/alipay/alipay-sdk-php-all/blob/master/v3/docs/Api/AlipayTradeApi.md)。

## 判断能否交付

| 返回结果 | 收银端处理 |
| --- | --- |
| `err == nil` 且 `sale.State == paykoi.PaymentPaid` | 核对本地账户、商户订单号、渠道交易号、金额和币种，再按交易号幂等入账。确认订单未撤销或退款后交付 |
| `err == nil` 且 `sale.State == paykoi.PaymentPending` | V2 已验签的 `10003` 表示等待顾客确认。保留原单，提示顾客在支付宝中完成操作，继续查单 |
| 本地校验返回 `ErrInvalidRequest` 或 `ErrUnsupported` | SDK 未提交付款请求，先检查本地配置和入参 |
| 超时、签名错误、响应字段冲突或渠道报错 | 保留原单，暂停交付。可用 `errors.As` 读取 `*alipay.APIError` 的渠道错误码。系统繁忙、重复交易、状态冲突等情况先查原单，不能直接重新收款 |

同步支付成功要求验签通过、订单号与金额一致、交易号有效且存在可解析的买家付款时间。`Amount` 和 `Captured` 采用原单总额 `total_amount`，买家实付、商户实收可能因优惠而不同。`PaidAt` 取 `gmt_payment` 并转换为 UTC。参见[支付宝响应模型](https://github.com/alipay/alipay-sdk-java-all/blob/master/v3/src/main/java/com/alipay/v3/model/AlipayTradePayResponseModel.java)。

V3 仅对 HTTP 200 的合法业务响应确认付款。当前未验证 V3 需要买家确认时的具体返回格式，SDK 不根据 HTTP 202 或未知错误码猜测交易状态。异步扣款受理也不会被确认为已支付。

## 用原单查证

单次查询用 `client.Lookup(ctx, ref)`。需要等待顾客确认时，可参考 [Confirm](../examples/alipaybarcode/flow.go)。下面的 `savedAccount`、`order` 和已知的 `knownTradeID` 均来自本地可信记录。尚无渠道交易号时将其留空。原请求已经超时的，使用独立且有时限的查单上下文。

```go
ref := paykoi.PaymentRef{OrderID: order.OrderID, TradeID: knownTradeID}
verified, lookupErr := alipaybarcode.Confirm(
    lookupCtx, client, savedAccount, ref, order.Amount,
)
if lookupErr == nil && verified.State == paykoi.PaymentPaid {
    // 与同步支付和通知共用幂等入账流程。
}
```

示例每次等待 5 秒后查询，只在待支付状态继续，最多查 12 次。首次查到交易号后，后续查询绑定该交易号。若账户、订单或金额不符，立即报错。遇到未知状态、查单报错或上下文结束，交由应用复核。达到次数上限仍待付时，返回最后的待付快照。这个示例只依赖 `PaymentLookup`，不能再次扣款或撤销交易。

## 根据实际结果处理撤销

| 商户意图 | 方法 | 资金影响 |
| --- | --- | --- |
| 仅关闭未付款的订单 | `Close` | 不发起退款 |
| 支付超时或结果未知，查单后仍不能确认，商户决定终止交易 | `Cancel` | 可能关闭未付款交易，也可能退回已扣款项 |
| 已确认付款，顾客要求退货 | `Refund` | 使用独立的退款请求号，支持部分退款 |

仅在符合[支付宝撤销条件](https://aipay.alipay.com/docs/subscribe/api-list/other-basic-interfaces/trade-cancel.html)且业务明确允许退款时单独执行下面的操作。先暂停该单的交付，防止异步通知或并发查单触发发货。传入两个交易标识时，SDK 会额外核对它们的关联，业务层仍负责判断是否应撤销。

```go
result, cancelErr := client.Cancel(ctx, paykoi.CancelRequest{Ref: ref})
if cancelErr == nil && result.State == paykoi.OperationSucceeded {
    switch result.Action {
    case paykoi.CancelClosed:
        // 记录未付款关闭。
    case paykoi.CancelRefunded:
        // 保留原收款记录，核对退款流水，避免再次退款。
    }
}
```

只有交易标识匹配、实际动作明确且 `retry_flag=N` 时，SDK 才确认撤销成功。缺少动作或渠道建议重试时，结果仍为 `OperationUnknown`。`RetryRequested` 对应已验签响应里的重试提示，即使返回渠道错误也可能为真。应用应复核原单并控制重试，SDK 不自动重试、撤销或退款。

## 离线验证

```sh
go test -count=1 ./alipay ./examples/alipaybarcode -run 'Test(Barcode|Cancel|Confirm)'
```

测试使用本地生成的密钥和进程内响应，覆盖 V2、V3、证书代调用、等待确认、查单、错单、超时与撤销。上线前仍须使用已开通相应能力的商户核验支付、待确认和撤销回包。
