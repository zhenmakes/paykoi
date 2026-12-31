# 支付宝服务商接入

[直连商户接入](alipay.md) · [授权示例源码](../examples/alipayisv/flow.go) · [通知处理](events.md)

服务商使用自己的第三方应用签名。商家在支付宝授权后，服务商在后端用该商家的授权令牌发起交易。商家无需交出私钥。可选择普通公钥或证书模式，默认使用沙箱。已用本地签名报文验证，尚未完成真实商家沙箱联调和生产验证。

| 能力 | 接口 | 使用条件 |
| --- | --- | --- |
| 引导授权、校验回调 | `AuthorizationURL`、`AuthorizationCode` | 宿主应用管理登录会话和一次性 `state` |
| 换取、查询及刷新授权 | `Exchange`、`ExchangeAll`、`QueryGrant`、`Refresh` | 服务端处理，应用保管令牌 |
| 创建商户客户端 | `Merchant` | 向支付宝查询并核对当前授权 |
| 扫码下单 | `StartQR` | 商家已具备当面付能力，并授权服务商代调用 |
| [付款码支付与交易撤销](alipay-barcode.md) | `PayBarcode`、`Cancel` | 使用具备相应权限的商家客户端，撤销前核对原交易 |
| 查单、关单、退款和查退 | `Lookup`、`Query`、`Close`、`Refund`、`LookupRefund` | 使用原收款商家的有效授权 |
| [下载交易账单和资金账单](alipay-bills.md) | `DownloadBill`、`DownloadBillFile` | 通过 `Merchant` 绑定的客户端调用，商家及服务商须有相关权限 |
| 交易及应用网关验签 | `VerifyEvents`、`Messages().VerifyEvents` | 签名表单需同时标识服务商应用、商户应用、商家 UID |

**下单限制**　`Create`、`Start`、`StartWAP` 和 `StartApp` 在服务商模式下返回 `paykoi.ErrUnsupported`。PayKoi 的这几个入口会把本地签名的参数交给浏览器或 App，加入授权令牌会把可重复使用的凭据一起发出去。请通过服务端调用 `merchant.StartQR` 或 `merchant.PayBarcode`。参见[商家授权凭据的保管要求](https://aipay.alipay.com/article/3760)和[PHP SDK 的本地签名流程](https://github.com/alipay/alipay-sdk-php-all/blob/master/v2/aop/AopClient.php#L279-L412)。

## 1. 配置第三方应用

在支付宝开放平台配置服务商应用公钥或证书、商家授权回调地址和所需产品权限。把授权回调与订单的 `notify_url` 分开。以下示例使用同一沙箱应用的密钥，其他配置见[环境与证书配置](alipay-certificates.md)。

```go
isv, err := alipay.NewISV(alipay.ISVConfig{
    AppID:           isvAppID,
    PrivateKey:      isvPrivateKey,
    AlipayPublicKey: alipayPublicKey,
    Protocol:        alipay.V2, // 可省略，或显式选择 alipay.V3
})
if err != nil {
    return err
}
```

`isv` 可以在同一应用的多个请求间复用。它没有默认收款商家。每次绑定商家都会产生独立的交易客户端。

## 2. 取得商家授权

[示例包](../examples/alipayisv/flow.go)提供单进程、单商户授权流程。导入 `github.com/zhenmakes/paykoi/examples/alipayisv`，在应用启动时创建一次 `flow := alipayisv.New(isv, redirectURI)`。回调地址应读取已登记的固定配置。SDK 要求 HTTPS，本地调试允许回环地址使用 HTTP。

1. 从已登录的服务端会话取得绑定当前用户和租户的 `sessionID`。调用 `link, err := flow.Begin(sessionID)`，成功后引导商家打开 `link`。示例使用随机 `state`，五分钟后失效，同会话再次发起会作废旧链接。
2. 授权回调处理器使用同一会话调用 `grant, err := flow.Complete(r.Context(), sessionID, r.URL.RawQuery)`。示例拒绝解析错误、重复参数、应用号或状态不匹配的请求。校验成功后，在发出换令牌请求前原子地消费状态。失败时重新发起授权。
3. 对照当前租户允许绑定的收款主体，检查签名响应中的商家 UID 和商户应用号。保护存储 `Grant`，防止一个租户覆盖另一租户的绑定。多实例部署需要共享、带过期时间且能原子校验并删除的状态存储。

自己实现回调时，用 `url.ParseQuery(r.URL.RawQuery)` 完整解析并处理错误，再用 `isv.AuthorizationCode(params, expectedState)` 校验。SDK 不保存状态。授权码只能用一次，消费状态后按场景选择一个换取接口。参见[应用授权流程](https://developer.alibaba.com/docs/doc.htm?articleId=104110&docType=1&source=search&treeId=94)。

- **单份授权**　`isv.Exchange(ctx, code)` 兼容顶层字段和单元素 `tokens` 数组。多份授权会返回 `paykoi.ErrUnsupported`，该授权码已经使用。
- **可能批量授权**　直接调用 `isv.ExchangeAll(ctx, code)`，逐一核对返回的 `[]alipay.Grant`。遇到重复商户绑定、重复授权令牌、字段冲突或不完整记录，整批失败。返回结构参照[支付宝 Java SDK V2](https://github.com/alipay/alipay-sdk-java-all/blob/master/v2/src/main/java/com/alipay/api/response/AlipayOpenAuthTokenAppResponse.java)和 [V3](https://github.com/alipay/alipay-sdk-java-all/blob/master/v3/src/main/java/com/alipay/v3/model/AlipayOpenAuthTokenAppResponseModel.java)。

## 3. 绑定商家并下单

从服务端按当前租户与订单读取已核准的 `grant`。下单前保存订单号、收款主体、金额和币种。以下代码只把二维码内容交给展示层。

```go
merchant, err := isv.Merchant(ctx, grant)
if err != nil {
    return err
}
session, err := merchant.StartQR(ctx, paykoi.StartRequest{
    Order: paykoi.CreateRequest{
        OrderID: orderID, Subject: "测试订单",
        Amount: paykoi.Amount{Minor: 100, Currency: paykoi.CNY},
        NotifyURL: notifyURL,
    },
})
if err != nil {
    return err
}
qr, ok := session.Next.(paykoi.QRCode)
if !ok {
    return paykoi.ErrInvalidResponse
}
// 保存 session.Account 和 session.Ref，使用应用自己的方法展示二维码。
return displayQR(qr.Content)
```

`Merchant` 内部会执行 `QueryGrant`，无需预先查询。它检查授权状态、商户应用号、收款商家和生效区间。客户端会在已知的截止时间后拒绝交易。授权可能提前撤销，已缓存的客户端不会在每笔交易前重新查授权，支付宝仍可能拒绝当前操作。`GrantInfo.AuthMethods` 可用于展示授权范围。

| 授权记录 | 订单里的 `AccountRef` | 含义 |
| --- | --- | --- |
| `Environment` | `Environment` | `sandbox` 或 `production`，缺少环境的旧授权仅可用于沙箱 |
| `ISVAppID` | `AppID` | 发起签名的服务商应用 |
| `AuthAppID` | `AuthorizedAppID` | 授权的商户应用 |
| `SellerID` | `MerchantID` | 来自授权响应 `user_id` 的收款商家 UID |

扫码下单成功只代表取得二维码。使用 `merchant.Lookup(ctx, session.Ref)` 或交易通知核对实际付款。按订单留存的账号、订单号、金额、币种和支付状态决定是否入账。查退与退款共用同一个原始退款请求号。详见[交易说明](alipay.md)。

## 4. 保管与更新令牌

- 将应用标识、商家 UID、`RefreshExpiresAt` 与两种令牌关联保存。`AppAuthToken` 和 `AppRefreshToken` 需显式加密存储，默认 JSON 序列化会忽略这两个字段。禁止把原始回调、令牌、完整请求或私钥写入日志。
- 同一商户授权应串行刷新。调用 `next, err := isv.Refresh(ctx, grant)`。成功后原子替换整份授权、丢弃缓存客户端，再用 `isv.Merchant(ctx, next)` 重新绑定。SDK 不启动后台任务，不会改写旧客户端或自动重试支付。
- `re_expires_in` 仅用于刷新令牌的截止时间。零值 `RefreshExpiresAt` 表示没有返回截止时间。换取响应的旧字段 `expires_in` 不用来决定交易授权有效期。绑定时以[授权查询](https://github.com/alipay/alipay-sdk-java-all/blob/master/v2/src/main/java/com/alipay/api/response/AlipayOpenAuthTokenAppQueryResponse.java)中的有效状态、时间范围和剩余秒数为准。
- 缺少可用刷新令牌、授权失效或主体冲突时停止代调用。检查 `errors.Is(err, alipay.ErrInvalidGrant)` 和签名错误响应 `*alipay.APIError`，必要时请商户重新授权。超时的交易应核对原单。

## 5. 核验回调

有交易客户端时，使用 `merchant.VerifyEvents` 或独立的 `merchant.Messages().VerifyEvents`。重启后或授权过期时，可按历史订单保存的 `AccountRef` 本地验签。此入口只需要对应的验签公钥和账号信息，不查询授权，也不能发起交易。

```go
verifier, err := isv.Notifications(savedAccount)
if err != nil {
    return err
}
batch, err := verifier.VerifyEvents(ctx, input)
if err != nil {
    return err
}
return applyOnce(batch) // 由宿主应用完成去重、入账及应答
```

从可信订单或订阅记录选择 `savedAccount`。回调参数只能辅助定位候选记录。签名表单的 `app_id`、`auth_app_id` 和 `seller_id` 任何一个不符或缺失，验证都会失败。个别应用网关消息可能缺少商家标识，这时不要据此入账或变更订阅。处理指南见[通知与事件](events.md)。

## 协议与验证

| 操作 | V2 | V3 |
| --- | --- | --- |
| 换取、刷新 | `alipay.open.auth.token.app` | `POST /v3/alipay/open/auth/token/app` |
| 授权查询 | `alipay.open.auth.token.app.query` | `GET /v3/alipay/open/auth/token/app/query` |
| 代商户交易 | `app_auth_token` 放在公共表单参数中参与签名 | `Alipay-App-Auth-Token` 请求头，签名串追加令牌行 |

V3 授权查询的令牌位于查询串，代理与监控也需要脱敏。协议对照见[官方 PHP 授权查询](https://github.com/alipay/alipay-sdk-php-all/blob/master/v3/docs/Api/AlipayOpenAuthTokenAppApi.md)、[Java V3 签名](https://github.com/alipay/alipay-sdk-java-all/blob/master/v3/src/main/java/com/alipay/v3/util/AlipayConfigUtil.java#L108-L127)和 [V2 当面付代调用](https://developer.alibaba.com/docs/doc.htm?articleId=104837&docType=1&treeId=180)。沙箱授权入口参考 [Go SDK 的地址定义](https://github.com/smartwalle/alipay/blob/v3.2.31/authorize_type.go#L8-L11)。沙箱主机、授权回跳和实际产品权限仍需联调确认。

在仓库根目录运行 `go test -count=1 ./alipay ./examples/alipayisv`。测试使用进程内 HTTP 响应和临时密钥，覆盖签名、状态重放、批量授权、刷新换号、同单号并发和跨商家通知。
