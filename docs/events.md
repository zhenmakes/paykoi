# 支付通知与消息服务

**评审草案** · [支付模型](payment-models.md) · [SDK 调研与验收用例](design-review.md)

目标是让应用能回答三件事。通知来自哪个账号？哪一项资源发生了什么变化？能否据此记账？已经实现支付宝交易通知与标准 1.1 订阅变更消息的独立验证入口。其他产品和渠道用于设计对照，当前能力见[支付宝接入指南](alipay.md)。

## 1. 入口与结果分离

| 来源 | 应用接收方式 | 产物 |
| --- | --- | --- |
| 下单时传入的 `notify_url` | 对应交易产品的通知处理器 | 支付、退款或其他交易变化 |
| 支付宝应用网关消息 | 按已配置的消息产品与版本验签，识别 `msg_method` | 订阅、投诉等独立资源的变化 |
| 其他渠道 Webhook | 按端点绑定的渠道协议验证请求头、原始报文或通知项 | 单个事件或一批事件 |
| 服务端查单、查退 | 使用历史支付单绑定的账号主动查询 | `PaymentSnapshot` 或 `Refund`，与通知共用业务处理逻辑，不虚构事件号 |
| 浏览器 `return_url` | 展示订单进度，必要时触发服务端查询 | 不进入收款事件处理器 |

同一支付宝客户端可提供不同的交易通知验证器和应用网关验证器。应用明确选择入口，验证器不根据请求体自动切换协议、环境或商户。接入普通电脑网站支付不要求启用订阅消息服务。

[服务商模式](alipay-isv.md)要求签名表单中的 `app_id`、`auth_app_id` 和 `seller_id` 同时匹配服务商应用、商户应用和收款商家。使用订单或订阅中留存的 `AccountRef` 调用 `isv.Notifications(account)` 可在本地验签，无需交易令牌。商户身份不全的消息会被拒绝。

## 2. 验证请求

```go
type WebhookInput struct {
    Method     string
    RequestURI string
    Header     http.Header
    Body       []byte
    ReceivedAt time.Time
}

type EventVerifier interface {
    VerifyEvents(context.Context, WebhookInput) (EventBatch, error)
}

type EventBatch struct {
    Events []Event
    Ack    Acknowledgement
}

type Acknowledgement struct {
    StatusCode  int
    ContentType string
    Body        []byte
}
```

1. 应用按端点配置定位商户与验签器，限制请求体大小，提供原始字节、完整多值请求头和本地接收时间。在解析表单或 JSON 中间件改写正文之前读取。签名协议需要外部 URL 时由受信任配置提供，不直接信任转发请求头。
2. 验证器按对应协议检查签名、证书或公钥、适用的时间窗与重放条件。支付宝表单按协议解码并拒绝重复字段，禁止合并 URL 参数。Stripe 使用原始字节。微信支付先验签，再解密资源并校验账号。验签前仅解析定位协议所需的最少字段。
3. 用受信任配置、验证后的收款方、应用标识以及历史绑定核对归属。合法签名不能替代账号核对。缺少必须字段或明确不匹配时返回错误。协议允许省略的字段若导致归属无法确定，只能进入隔离核对流程。
4. 按渠道类型、版本与业务字段分类，转换时间、金额和引用。验证失败返回空批次与错误。成功的批次至少有一项，未识别的已验证消息也要有明确去向。
5. `Ack` 只描述该端点的成功响应。验证器不写 `http.ResponseWriter`，不发货，不写数据库。应用完成渠道要求的处理或可靠接收后才发送成功响应。

## 3. 事件信封与业务载荷

```go
type Event struct {
    Account    AccountRef
    Source     string
    EventID    string
    DeliveryID string
    RawType    string
    Version    string
    OccurredAt *time.Time
    SentAt     *time.Time
    ReceivedAt time.Time
    Data       EventData
}

type EventKind string
type EventData interface{ Kind() EventKind }

type PaymentChanged struct{ Payment PaymentSnapshot }
type RefundChanged struct{ Refund Refund }
type SubscriptionChanged struct {
    SubscriptionID    string
    Change            string
    State             string
    PeriodEnd         *time.Time
    CancelAtPeriodEnd *bool
    RelatedPayment    *PaymentRef
}
type Unresolved struct {
    ResourceType string
    ResourceID   string
    Payment      *PaymentRef
    RawStatus    string
    Reason       string
}

func (PaymentChanged) Kind() EventKind      { return "payment.changed" }
func (RefundChanged) Kind() EventKind       { return "refund.changed" }
func (SubscriptionChanged) Kind() EventKind { return "subscription.changed" }
func (Unresolved) Kind() EventKind           { return "unresolved" }
```

- `Source` 表示交易通知、应用消息或渠道 Webhook，生产者身份由 `Account` 确定。`EventID` 是渠道提供的稳定事件标识，`DeliveryID` 仅在渠道提供独立投递标识时填写。缺失留空，不拿交易号或本地随机数冒充。
- `RawType` 和 `Version` 保留渠道事件名和协议版本。`OccurredAt` 指业务发生时间，`SentAt` 指发送时间。不能拿接收时间补缺失的付款时间。
- `Data` 必须有一个具体值。`Kind()` 由载荷类型决定，状态只存于对应资源。例如 `payment.changed` 搭配 `Payment.State == "paid"`。避免同一事件同时携带独立的“成功布尔值”和冲突状态。载荷中的账号必须与信封一致。
- 核心已支持 `payment.changed`、`refund.changed`、`subscription.changed` 和 `unresolved`。后续按需加 `complaint.changed`、`dispute.changed`、`split.changed`、`capture.changed` 等。应用必须处理未知类型。新事件的加入不应迫使现有实现修改接口。
- `Unresolved.Reason` 为固定原因码，如 `unknown_type`、`ambiguous_status`、`missing_reference`。只保留核对所需标识。默认不在事件中携带原始签名、表单、完整 JSON、买家资料或调起参数。如确需重放，应用另行控制原文的保留、加密、访问及删除。

`Event` 是进程内 Go 模型。应用若需投递到队列，须显式保存自己的消息版本、载荷种类和必要字段。避免直接把含接口字段的 Go 结构作为长期存储格式。

## 4. 支付宝的两种消息

### 4.1 交易通知优先判断业务类型

依据[支付宝交易异步通知](https://aipay.alipay.com/docs/vibe-pay/ai-web-app-payment-qianyi/api-list/async-notify-verify.html)。下表假设已完成签名、商户和字段校验。遇到矛盾证据优先核对，不套用后面的普通支付分支。

| 验证后的信息 | 模型与处理 |
| --- | --- |
| 同时包含 `gmt_refund`、`refund_fee`、`out_biz_no`，符合退款通知条件 | `refund.changed`，商户退款请求号取 `out_biz_no`，累计额取 `refund_fee`。即使 `trade_status` 仍为 `TRADE_SUCCESS` 也不再报收款 |
| 只有部分退款或分账线索，特别是仅有 `out_biz_no` | 无法仅凭这个字段区分退款与分账。已匹配分账产品及请求时送分账处理器，否则 `unresolved` |
| `TRADE_CLOSED` 且具备未付关单证据，如 `gmt_close`、零退款额并且没有付款或退款冲突 | `payment.changed / closed`。如本地已有成功收款，进入核对 |
| 只有 `TRADE_CLOSED`，缺少关闭原因 | 既可能未付关闭，也可能已付后全退。保留原始状态，查支付、退款或账单，不能清除收款记录 |
| 普通支付通知为 `TRADE_SUCCESS`，无 `out_biz_no` 及其他冲突证据 | `payment.changed / paid`，校验原始订单总额 `total_amount`。不得用买家实付或商家实收替代 |
| `TRADE_FINISHED`，原交易已完成 | 表示原交易已结束。核对历史收款与退款，不产生第二笔收款。首次才见到该状态时先查单核实 |
| `WAIT_BUYER_PAY` 或无法识别的新状态 | 前者为 `pending`，后者进入 `unresolved`。两者都不触发发货 |

**查单并不包含所有通知线索。** 查单响应只有 `TRADE_CLOSED` 时，`Lookup` 返回 `unknown` 并保留原始状态。交易历史与退款明细由应用关联。[兼容接口](../alipay/payment.go)复用分类逻辑，对退款、分账与其他非支付事件返回错误。仅凭旧接口的 `StatusClosed` 不能判断关闭原因。

### 4.2 应用网关消息按产品解码

以[支付宝订阅变更消息](https://aipay.alipay.com/docs/subscribe/api-list/individual-group-seat/subscription-changed.html)为例，`notify_id` 映射为事件号，`msg_method` 为原始类型，`utc_timestamp` 为发送时间。验证所属应用与消息版本后，再解析 `biz_content` 中的业务变更。

| `change_type` | 处理目标 | 不应产生的副作用 |
| --- | --- | --- |
| `active`、`period_extend` | 保存订阅生效或续期事实，按需要关联支付单 | 仅凭订阅通知再次记账 |
| `cancel_at_period_end` | 标记周期结束时取消并保留周期截止时间 | 立即收回尚未到期的权益 |
| `cancel` | 应用根据已确认的订阅状态处理取消 | 自动发起退款 |

缺少关联支付号时仍可独立处理可定位的订阅变更。缺少订阅身份则先核对。投诉以[投诉产品](https://aipay.alipay.com/article/3249)自己的案件编号和处理规则为准，不能据此确认退款或拒付。

## 5. 其他渠道的映射与应答

| 渠道 | 验证和业务判断 | 成功接收后的应答 |
| --- | --- | --- |
| 支付宝交易通知 | 按上表区分收款、关单和退款 | HTTP 200，纯文本 `success` |
| 支付宝订阅变更 | 按该消息服务约定解析 `msg_method` 和业务内容 | 该产品要求正文 `success` |
| [微信支付 V3](https://pay.wechatpay.cn/doc/v3/merchant/4013070368) | `TRANSACTION.SUCCESS` 是通知类型，解密后还需检查 `trade_state`、商户、应用、单号和金额。`REFUND` 不能代替[单笔退款状态](https://pay.wechatpay.cn/doc/v3/merchant/4013071031) | HTTP 200 或 204，空正文 |
| [Stripe Webhook](https://docs.stripe.com/webhooks) | 验证原始请求体与签名头。[Checkout Session](https://docs.stripe.com/api/checkout/sessions/object) 完成时可能仍为 `unpaid`。延期支付继续等待或查证 | 快速返回成功的 2xx |
| [Adyen Webhook](https://docs.adyen.com/development-resources/webhooks/handle-webhook-events) | 按产品校验通知，处理重复和先后顺序。同一 `eventCode` 和 `pspReference` 仍可能带有更新信息 | 可靠接收后按产品返回成功状态，如 HTTP 202 |

## 6. 重复、乱序与恢复

```mermaid
flowchart TD
    I["请求"] --> V{"验证与归属检查"}
    V -->|"失败"| X["按协议拒绝或等待重试"]
    V -->|"通过"| D["分类并可靠接收"]
    D -->|"已知资源"| H["按支付单或操作号核对"]
    D -->|"无法归类"| Q["隔离并安排核对"]
    L["主动查单或查退"] --> H
    H --> M{"是否有新的资金事实"}
    M -->|"有"| T["事务写入流水和待处理任务"]
    M -->|"没有"| N["保留已有结果"]
    M -->|"冲突"| Q
```

### 三层去重

1. **投递**　有稳定事件号时按账号范围、事件流和事件号识别重投。支付宝相同通知重试沿用 `notify_id`。同号不同关键内容需要核对。无稳定事件号时用渠道定义的资源及版本信息筛查，不能只按交易号丢弃后续通知。
2. **资金**　支付通知和主动查询可以同时到达。按实际收款流水或扣款号去重。退款按原支付和商户退款号关联渠道退款号。操作号晚到时补充同一记录。缺少可靠关联时先查证。事件时间辅助排序，不能单独决定是否覆盖历史。
3. **履约**　应用按业务订单或权益周期设置唯一约束。已确认流水、业务状态与后续任务在同一事务提交，外部调用使用可重试任务。两笔不同收款对应同一业务订单时记录两笔资金，第二笔进入人工核对。

**失败处理**　验签失败或账号冲突不返回成功。批次中有通知项验证失败时不交付部分可信结果，按渠道规则响应。已验证但暂不支持的消息在可靠保存和告警后，按产品规则决定是否确认。存储失败不能提前应答成功。若已写入待处理队列，重复投递必须能恢复未完成的任务。

**应答时限**　将快速验证与业务执行分开。对要求先安全接收再处理的渠道，先校验来源与完整性并持久化，按时应答，再异步处理业务数据。下游查单、耗时任务和发货不占用应答时间。

完整的金额推演与回归条件见[验收用例](design-review.md#cases)。
