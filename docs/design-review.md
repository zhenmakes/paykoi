# 支付 SDK 调研与验收用例

**评审草案** · [支付模型](payment-models.md) · [通知与事件](events.md)

以下链接指向各 SDK 的源文件或渠道文档。对照重点是对象关系、状态语义和接入成本。PayKoi 的类型由 Go 调用场景决定，表中的渠道均为设计样本，实际支持范围以 [README](../README.md) 为准。

## 1. 从 Java SDK 中借鉴什么

| 参考实现 | 观察 | PayKoi 的取舍 |
| --- | --- | --- |
| Pay-Java 的 [PayService](https://github.com/egzosn/pay-java-parent/blob/master/pay-java-common/src/main/java/com/egzosn/pay/common/api/PayService.java)、[AssistOrder](https://github.com/egzosn/pay-java-parent/blob/master/pay-java-common/src/main/java/com/egzosn/pay/common/bean/AssistOrder.java) 和 [RefundOrder](https://github.com/egzosn/pay-java-parent/blob/master/pay-java-common/src/main/java/com/egzosn/pay/common/bean/RefundOrder.java) | 聚合层涵盖查询、关单和退款，分别表示商户与平台单号、本次退款和原订单金额 | 复用 `PaymentRef` 和金额语义。将大服务拆成单方法接口，返回具体类型，避免让每个渠道支持所有方法 |
| IJPay 的[微信统一下单模型](https://github.com/Javen205/IJPay/blob/master/IJPay-WxPay/src/main/java/com/ijpay/wxpay/model/UnifiedOrderModel.java) | 下单同时涉及子商户、用户标识等产品参数 | 通用模型只放公共字段，渠道包提供强类型选项和专属入口。该源文件仅用来比较建模方式，微信 V3 以官方 SDK 为准 |
| 支付宝 Java SDK 的[查单](https://github.com/alipay/alipay-sdk-java-all/blob/master/v3/src/main/java/com/alipay/v3/model/AlipayTradeQueryResponseModel.java)、[退款](https://github.com/alipay/alipay-sdk-java-all/blob/master/v3/src/main/java/com/alipay/v3/model/AlipayTradeRefundResponseModel.java)与[查退](https://github.com/alipay/alipay-sdk-java-all/blob/master/v3/src/main/java/com/alipay/v3/model/AlipayTradeFastpayRefundQueryResponseModel.java) | 协议金额和时间有字符串表达。退款响应中的累计金额和查退明细中的单笔金额含义不同 | 原始格式留在适配器，分别映射 `RefundedTotal`、`Amount`，未返回时保留空值 |
| 微信支付 Java SDK 的[预支付](https://github.com/wechatpay-apiv3/wechatpay-java/blob/main/service/src/main/java/com/wechat/pay/java/service/payments/jsapi/model/PrepayResponse.java)、[交易](https://github.com/wechatpay-apiv3/wechatpay-java/blob/main/service/src/main/java/com/wechat/pay/java/service/payments/model/Transaction.java)、[退款金额](https://github.com/wechatpay-apiv3/wechatpay-java/blob/main/service/src/main/java/com/wechat/pay/java/service/refund/model/Amount.java)与[通知解析](https://github.com/wechatpay-apiv3/wechatpay-java#回调通知) | 预支付标识独立于交易。原交易、退款、付款人和结算金额可同时存在。通知验证需要请求上下文 | 收银台和支付状态分开。订单金额保留原价口径，附加金额按产品建模。验证入口支持原始请求 |
| Stripe Java 的 [PaymentIntent](https://github.com/stripe/stripe-java/blob/master/src/main/java/com/stripe/model/PaymentIntent.java) 与 [Charge](https://github.com/stripe/stripe-java/blob/master/src/main/java/com/stripe/model/Charge.java#L196-L203) | 一个支付意图可以多次尝试。`Charge.paid` 为真时可能只完成了授权 | 分开支付对象和交易尝试。核实实际扣款状态及金额后才确认收款 |
| Stripe Java 的 [Subscription](https://github.com/stripe/stripe-java/blob/master/src/main/java/com/stripe/model/Subscription.java) 与 [Invoice](https://github.com/stripe/stripe-java/blob/master/src/main/java/com/stripe/model/Invoice.java) | 订阅可以在周期末取消，账单也有自己的应收和结清状态 | 订阅合同、分期账单、实际支付和应用权益各自跟踪 |
| Adyen Java 的 [PaymentResponseAction](https://github.com/Adyen/adyen-java-api-library/blob/main/src/main/java/com/adyen/model/checkout/PaymentResponseAction.java)、[扣款](https://github.com/Adyen/adyen-java-api-library/blob/main/src/main/java/com/adyen/model/checkout/PaymentCaptureResponse.java)和[退款](https://github.com/Adyen/adyen-java-api-library/blob/main/src/main/java/com/adyen/model/checkout/PaymentRefundResponse.java) | 动作有跳转、二维码等不同载荷。原支付、扣款和退款可有各自的编号。`received` 表示收到请求 | 用 `Action` 表示下一步。操作与原始交易分别引用。受理映射为 `pending` |

**其他生态的交叉检查。** [GoPay 支付宝包](https://pkg.go.dev/github.com/go-pay/gopay/alipay)展示了按渠道方法组织功能的方式，[微信支付 Go SDK](https://pkg.go.dev/github.com/wechatpay-apiv3/wechatpay-go/core/notify)提供独立的通知解析器，[PHP Omnipay](https://omnipay.thephpleague.com/api/responses/)将跳转与成功分开表达。PayKoi 采用渠道客户端、按能力组合的 Go 接口及有具体类型的动作。只有字段含义、生命周期和校验规则能在多个产品中成立时，才推广为公共模型。

<a id="identifiers"></a>

## 2. 交易和退款怎样定位

下表的编号都以可信账号范围为前提。每一列表示不同含义，空缺表示该产品不需要这一层。商户侧 `OrderID` 始终由应用保存，并不保证每个渠道可按此字段查询。

| 产品 | 会话或调起标识 | `PaymentID` | `TradeID` 或 `CaptureID` | 退款定位及去重 |
| --- | --- | --- | --- | --- |
| [支付宝电脑网站支付](https://aipay.alipay.com/docs/vibe-pay/ai-web-app-payment-qianyi/api-list/alipay-trade-page-pay.html) | 本地签名跳转 | — | `trade_no` | [查退](https://aipay.alipay.com/docs/vibe-pay/ai-web-app-payment-qianyi/api-list/alipay-trade-fastpay-refund-query.html)需 `out_request_no` 和原 `out_trade_no` 或 `trade_no`。按原支付和请求号去重，不依赖另一个渠道退款号 |
| [微信支付 JSAPI](https://github.com/wechatpay-apiv3/wechatpay-java/blob/main/service/src/main/java/com/wechat/pay/java/service/payments/jsapi/model/PrepayResponse.java) | `prepay_id` 供调起使用 | — | `transaction_id` | [申请](https://github.com/wechatpay-apiv3/wechatpay-java/blob/main/service/src/main/java/com/wechat/pay/java/service/refund/model/CreateRequest.java)时保存 `out_refund_no`，[查询](https://github.com/wechatpay-apiv3/wechatpay-java/blob/main/service/src/main/java/com/wechat/pay/java/service/refund/model/QueryByOutRefundNoRequest.java)按该号定位。`refund_id` 后到时关联同一笔 |
| [Stripe Checkout 支付模式](https://docs.stripe.com/api/checkout/sessions/object) | Session ID | PaymentIntent ID | Charge ID | [退款](https://docs.stripe.com/api/refunds/create)可引用 Charge 或 PaymentIntent，结果保存 Refund ID。请求幂等键单独管理 |
| [PayPal Orders](https://developer.paypal.com/docs/api/orders/v2/) | 买家确认动作 | Order ID | Capture ID | [按扣款发起退款](https://developer.paypal.com/docs/api/payments/v2/)，保留独立 Refund ID。不能把 Order ID 填入扣款字段 |
| Adyen Checkout | 按具体动作 | 原支付 `pspReference` | 扣款操作 `pspReference` | 退款保留原支付、可选的扣款引用和本次操作引用。后续[失败或退回通知](https://docs.adyen.com/online-payments/refund/)关联原操作 |

### 接口返回如何解释

| 调用 | 能确认的内容 | 下一步 |
| --- | --- | --- |
| [支付宝关单](https://aipay.alipay.com/docs/vibe-pay/ai-web-app-payment-qianyi/api-list/alipay-trade-close.html) | 针对未付款交易 | 与付款通知并发时核对实际结果，不能自动转成退款 |
| [支付宝退款](https://aipay.alipay.com/docs/vibe-pay/ai-web-app-payment-qianyi/api-list/alipay-trade-refund.html) | 成功响应还要检查 `fund_change`。`Y` 提供本次资金变化证据，`N` 或缺少字段时结论不足 | 保存原请求号并查退。重复调用不新增请求号 |
| [支付宝查退](https://aipay.alipay.com/docs/vibe-pay/ai-web-app-payment-qianyi/api-list/alipay-trade-fastpay-refund-query.html) | `refund_status=REFUND_SUCCESS` 可确认成功，`refund_amount` 为该次金额 | 查询过早状态可能缺失，应延后复查，不能凭接口成功码提前结案 |
| [微信支付退款](https://pay.wechatpay.cn/doc/v3/merchant/4013071031) | `PROCESSING / SUCCESS / CLOSED / ABNORMAL` | 分别进入 `pending / succeeded / closed / review`。申请受理不增加已退金额 |
| [Stripe 幂等请求](https://docs.stripe.com/api/idempotent_requests) | API v1 开始执行后，同键重试可能返回先前的错误结果，包括 HTTP 500 | 应用持久化请求身份，核实原操作。避免假定换键即可安全重试或渠道永久保留幂等键 |
| [Adyen 退款](https://docs.adyen.com/online-payments/refund/) | 可能先收到成功受理信息，随后收到 `REFUND_FAILED` 或 `REFUNDED_REVERSED` | 区分处理失败和已退资金退回。已有账务记录时新增关联调整 |

<a id="cases"></a>

## 3. 验收用例

以下均为设计阶段的预期行为，没有向渠道发送请求。SDK 验收看返回值和校验结果，应用验收看持久化、余额与履约次数。

### 一笔 100 元订单，两次退款

示例使用虚构编号，金额均为分。`P1` 是商户支付单，`T1` 是原收款流水。`R1` 申请 3000，`R2` 申请 2000。表中的预留只在应用中维护。

| 顺序 | 输入 | 预期处理 | 已收 | 已退 | 预留 | 可新退上限 |
| --- | --- | --- | ---: | ---: | ---: | ---: |
| 1 | 收款通知和查单同时确认 `T1` | 只记录一次收款，履约一次 | 10000 | 0 | 0 | 10000 |
| 2 | `R1` 请求发出后超时 | 保留原请求及预留 | 10000 | 0 | 3000 | 7000 |
| 3 | `R1` 查退确认成功 | 预留转为已退 | 10000 | 3000 | 0 | 7000 |
| 4 | `R2` 已受理 | 等待结果 | 10000 | 3000 | 2000 | 5000 |
| 5 | `R2` 的支付宝退款通知只给出累计 5000，交易状态仍为 `TRADE_SUCCESS` | 识别为退款，记录累计快照。按 `R2` 查单笔金额，核实前暂停新退款 | 10000 | 3000 | 2000 | 暂停 |
| 6 | `R2` 查退确认本次 2000 | 核销预留，累计与明细一致 | 10000 | 5000 | 0 | 5000 |
| 7 | `R1` 的旧通知晚到，累计值为 3000 | 不覆盖新快照，不重复退款 | 10000 | 5000 | 0 | 5000 |
| 8 | 两个并发请求各申请 4000 | 应用原子预留，最多放行一笔 | 10000 | 5000 | 4000 | 1000 |

### 边界条件

| 场景 | SDK 验收 | 应用验收 |
| --- | --- | --- |
| 同一商户单号出现在不同商户或沙箱、生产环境 | 各自校验所属账号 | 不串单。更换密钥后仍能关联原支付 |
| 金额精度 | CNY 1.23 → 123，JPY 1 → 1，KWD 1.001 → 1001。拒绝 CNY 1.001、溢出与不支持的币种 | 核对币种与原交易总额，不用折后实付替代 |
| 表单字段重复、正文被改写、账号不匹配、批次中一项验签失败 | 返回验证错误，空批次 | 无入账，无成功应答 |
| 已验证的未知事件、版本或状态 | 保留原始标识和待核对原因 | 隔离并告警，未确认前不发货 |
| 支付宝部分退款、全额退款、未付超时 | 按[交易通知分类](events.md)分别解析。仅有 `TRADE_CLOSED` 时不猜原因 | 已付历史不被覆盖，重复通知不重复履约 |
| 退款请求缺少原交易标识或同号重复但金额不同 | 前者按产品校验，后者由应用比对原参数 | 拒绝冲突请求，不生成新的资金动作 |
| 仅授权或会话完成但待付款 | 返回授权或待付款状态，不能投影为已付 | 实际收款未确认前不发货 |
| 先收到退款通知，后收到付款通知 | 分别保留引用及事件时间 | 补查原交易和退款，已全退订单不补发权益 |
| 关单和支付成功并发、同一业务订单实际支付两次 | 各自保留请求和渠道流水 | 进入核对，最多履约一次 |
| 已持久化但应答丢失、存储失败后渠道重试 | 重新验证通知，保持相同资源引用 | 前者幂等确认，后者可重做，不能丢任务 |
| 订阅周期结束取消与立即取消 | 两种变更分别表达 | 遵守生效时间，避免越权退款 |

## 4. 实现进度与后续验收

1. **支付宝交易通知已实现。** 离线测试覆盖支付、分账线索、部分退款、全退、未付关单和缺字段。对应[交易事件验证器](../alipay/events.go)。
2. **支付宝交易操作已实现。** 支持查退、关单与退款。下一步按[接入指南](alipay.md)完成商户沙箱验收。退款预留、重复操作、人工核对与恢复仍需在业务应用验证。
3. **用不同渠道验证抽象。** 优先选择 Stripe Checkout 复核会话、授权和幂等，再用微信支付 V3 复核调起参数、加密通知和退款。各渠道须分别完成沙箱或相应测试环境验证。
4. **按实际产品扩展。** 出现订阅、分账或投诉场景时再增加对应消息和资源。只为已经验证的能力建立稳定公共接口。
