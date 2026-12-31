# PayKoi 支付模型设计

**评审草案** · [消息与事件](events.md) · [SDK 调研与验收用例](design-review.md) · [当前可用接口](../payment.go)

本文同时描述已落地的公共模型与后续渠道的设计。类型片段省略包声明和导入。可用的下单、查询、关单、退款与通知能力见[支付宝接入指南](alipay.md)。支付宝[服务商应用授权](alipay-isv.md)和[账单对账](alipay-bills.md)已实现，资金预授权、分账、争议等模型仍为草案。

## 1. 从一笔交易看模型边界

例如，商户订单 `B1` 应收 100 元。商户用 `P1` 发起支付宝收款，买家跳转后付款，支付宝交易号为 `T1`。随后商户分两次退 30 元和 20 元。此时应当能同时回答四个问题。

| 问题 | 对应记录 | 示例 |
| --- | --- | --- |
| 买家接下来要做什么 | `CheckoutSession` | 开始时跳转，完成后无需操作 |
| 原交易收了多少钱 | `PaymentSnapshot` | `P1 / T1` 已付款，原交易 100 元 |
| 哪几笔退款已确认成功 | 每个退款请求对应一笔 `Refund` | `R1` 成功 30 元，`R2` 成功 20 元，累计 50 元 |
| 如何得知结果 | 查单结果、已验证的 `Event` | 多次通知和一次查单可能指向同一笔收款 |

```mermaid
flowchart LR
    B["业务订单 · 应用维护"] -->|"0..n 笔"| P["商户支付单"]
    P -->|"0..n 次"| S["收银台会话"]
    P -->|"查询或通知"| T["支付快照"]
    T -->|"按渠道可选"| A["授权"]
    A -->|"0..n 次"| C["扣款"]
    T -->|"直接支付后"| R["退款"]
    C -->|"指定扣款后"| R
    E["已验证事件"] -.-> T
    E -.-> R
```

- **应用**保存业务订单、支付单与账号配置版本的关系，负责并发控制、幂等入账、权益发放、差异处理和重试调度。同一业务订单可换渠道，需先核实旧支付单，避免重复收款。
- **PayKoi**负责构造请求、校验渠道响应、转换金额与状态、验证通知，提供可独立使用的能力接口。核心包不依赖数据库、队列或特定 Web 框架。
- **渠道包**保留原生请求与响应、签名规则和渠道独有字段。根包不导入渠道包。例如微信 `openid`、子商户参数放在微信的类型化请求中，返回结果可以复用根包模型。禁止用任意扩展字段覆盖商户、金额、签名或回调地址。

## 2. 标识、账号和金额

```go
type AccountRef struct {
    Provider        string
    Environment     string
    MerchantID      string
    AppID           string
    SubMerchantID   string
    AuthorizedAppID string
}

type PaymentRef struct {
    OrderID   string
    PaymentID string
    TradeID   string
}

type Amount struct { // 已有类型，继续复用
    Minor    int64
    Currency string
}
```

| 标识 | 生成方与作用域 | 约束 |
| --- | --- | --- |
| 业务订单号 | 应用，如 `B1` | 不要求发给渠道，不进入通用 SDK 参数 |
| `AccountRef` | 从受信任的客户端配置和已核验的授权取得 | 支付宝服务商模式下，`AppID` 为服务商应用，`AuthorizedAppID` 为商户应用，`MerchantID` 为商家 UID。直连时 `AuthorizedAppID` 留空。密钥和密钥版本不参与交易去重 |
| `OrderID` | 商户支付单号，如 `P1` | 对应现有 `CreateRequest.OrderID`、支付宝与微信的 `out_trade_no`。一次支付重试沿用，另一次独立收款另建 |
| `PaymentID` | 渠道支付对象 | 如 Stripe PaymentIntent、PayPal Order。渠道无此层时留空 |
| `TradeID` | 渠道交易或尝试 | 如支付宝 `trade_no`、微信 `transaction_id`、Stripe Charge。一个 PaymentIntent 可经历多次尝试 |
| `SessionID` | 渠道收银台会话 | 如 Stripe Checkout Session。仅本地签名的支付宝跳转可以没有该值 |
| `CaptureID`、`RefundID` | 渠道扣款号、退款号 | 分别归属扣款和退款。商户操作号、渠道操作号分别存储 |
| `IdempotencyKey` | 调用方为一次写操作生成 | 仅用于支持该机制的接口。同一键绑定同一账号、操作和等价参数，不能替代商户单号 |

**定位规则**　一次调用只使用已绑定账号的客户端。`PaymentRef` 表示当前已知的关联，查单至少有一个渠道支持的定位字段。适配器列明可查询的标识，多个值一起提供时必须核对关联，无法核验时拒绝或另行查询。缺失字段留空，禁止用另一个编号填充。查单返回最新尝试时，保留原尝试记录。

**唯一性**　应用为每个渠道定义稳定的账号范围，默认由渠道、环境、商户及实际收款子商户组成，只有渠道按应用隔离单号时才加应用号。配置轮换保留历史绑定，不生成新支付单。各渠道限制见[对照表](design-review.md#identifiers)。

| 记录 | 应用侧建议的唯一键 |
| --- | --- |
| 支付单 | 账号范围 + `OrderID` |
| 实收流水 | 账号范围 + 资金资源类型 + 渠道收款流水号。按次扣款的产品使用 `CaptureID` |
| 支付宝退款 | 账号范围 + 原支付单 + `RequestID`，即使渠道没有独立的 `RefundID` 也能区分多笔部分退款 |
| 微信退款 | 账号范围 + `RequestID`。取得 `RefundID` 后在同一范围内增加唯一关联 |

这些键约束已取得有效标识的记录。未知的渠道单号不能用空字符串作为所有待处理记录的公共唯一键。

### 金额与时间

- `Amount` 表示一种币种的整数最小单位。使用大写 ISO 4217 代码和明确支持的币种精度表。例子为 12.34 CNY → 1234，100 JPY → 100，1.234 KWD → 1234。渠道支持哪些币种由各适配器声明。
- 按**渠道、接口、字段**选择换算规则。支付宝交易金额使用元字符串，部分[订阅消息](https://aipay.alipay.com/docs/subscribe/api-list/individual-group-seat/subscription-changed.html)使用分。[Adyen 的 ISK](https://docs.adyen.com/development-resources/currency-codes/) 使用两位渠道小数，5 ISK 在模型中为 5，在对应请求中为 500。
- 禁止浮点中转。拒绝溢出、无法精确表示的金额、未知精度和跨币种加减。创建支付、扣款、退款金额须为正，累计值允许零。渠道协议固定币种时可依协议补齐，其他场景不可猜测。
- 必填金额用值，未知或未提供的可选金额用 `*Amount`。缺失与明确为零含义不同。订单总额、买家实付、商家实收、优惠、手续费和结算净额各自保留口径，不能相互填补。
- 可选时间用 `*time.Time`，按协议指定时区解析后转 UTC。区分业务发生时间、消息发送时间、本地接收时间。现有 `CreateRequest.ExpiresAt` 继续以零值表示省略。

## 3. 发起支付与收银台

```go
type StartRequest struct {
    Order          CreateRequest
    IdempotencyKey string
}

type CheckoutSession struct {
    Account   AccountRef
    Ref       PaymentRef
    SessionID string
    ExpiresAt *time.Time
    Next      Action
}

type Action interface{ ActionKind() string }
type Redirect struct{ URL string }
type QRCode struct{ Content string }
type FormPost struct {
    URL    string
    Fields url.Values
}

func (Redirect) ActionKind() string { return "redirect" }
func (QRCode) ActionKind() string   { return "qr_code" }
func (FormPost) ActionKind() string { return "form_post" }
```

`StartRequest.Order` 复用现有的商户支付单号、标题、订单金额、通知地址、回跳地址及过期时间。应用选择已配置的产品客户端。需要额外必填字段的产品使用渠道专属方法，例如微信 JSAPI 预支付，不向通用请求不断追加可选字段。

| `ActionKind()` | 载荷 | 应用行为 |
| --- | --- | --- |
| `redirect` | `Redirect` | 跳转到渠道收银台 |
| `qr_code` | `QRCode` | 展示二维码，等待支付结果 |
| `form_post` | `FormPost` | 使用受信任地址和转义后的字段构造表单 |
| `sdk` | 渠道包具体类型，例如微信调起参数 | 只把前端必需的短期参数交给对应 SDK |
| `nil` 或未知动作 | 无动作或当前客户端不支持 | 无动作时查状态，未知动作提示不支持。两者都不能推断付款成功 |

调用方按动作的具体类型处理，保留默认分支，避免类型断言崩溃。动作可能包含一次性令牌，禁止作为业务日志或持久化事件的默认内容。浏览器回跳只触发刷新或查单。

如果创建时只有 `SessionID`，应用先把它绑定至 `OrderID`。渠道包提供按会话查询的入口，从已验证的会话结果或通知中补齐 `PaymentID`，再查实际支付。需要 3DS 等后续交互时，可继续返回新动作。会话完成、动作成功和款项确认分别判断。

顾客出示付款码时，收银端通过 [`BarcodePayer`](../instore.go) 将付款码交给渠道。`PayBarcode` 可以直接完成扣款，返回 `PaymentSnapshot`。应用只持久化可信订单和交易结果，禁止将付款码放入收银台会话、重试队列或日志。

## 4. 支付快照与状态

```go
type PaymentState string

type PaymentSnapshot struct {
    Account     AccountRef
    Ref         PaymentRef
    State       PaymentState
    RawStatus   string
    RawSubStatus string
    Amount      Amount
    Authorized  *Amount
    Captured    *Amount
    Refunded    *Amount
    PaidAt      *time.Time
    SellerReceivedAt *time.Time
    UpdatedAt   *time.Time
}
```

`Amount` 为原交易总额，`Authorized` 为获授权的金额，`Captured` 为累计成功收款毛额，`Refunded` 为已确认累计成功退款额。只有渠道给出或可无歧义推导时才填写。快照描述一个时点，字段不可当作本次账务增量。部分数据无法构成完整快照时，用[待核对事件](events.md)引用原交易。

| `PaymentState` | 含义 | 对应用的影响 |
| --- | --- | --- |
| `unknown` | 无法确认当前阶段 | 查证，保留已有事实 |
| `pending` | 等待买家、验证或渠道处理 | 展示进度，按需查单 |
| `authorized` | 已授权，尚未确认收款 | 可按产品能力扣款或撤销授权 |
| `partially_captured` | 已确认部分收款 | 记录扣款，按业务要求处理余款 |
| `paid` | 原支付已足额确认 | 校验账号、支付单、币种、金额、资金流水和退款情况后才可履约 |
| `closed` | 确认未收款且支付已关闭 | 停止该笔支付，保留业务订单 |
| `failed` | 渠道明确给出该支付的终局失败 | 允许应用评估重新发起。单次尝试失败不一定终结整笔支付 |

直接支付可以从 `pending` 到 `paid`。预授权可以从 `authorized` 经一次或多次扣款到 `paid`。先收到成功通知时允许跳过中间阶段。已付后的退款不抹掉原收款，争议、拒付也有自己的记录。部分扣款后释放剩余额度，已扣金额仍然存在。状态不按枚举序号比较。

**证据不足**　只收到支付宝 `TRADE_CLOSED` 时无法区分未付关闭与全额退款。微信 `REFUND` 也只能说明已转入退款流程。原始状态要保留，不能仅凭这两个值写入退款金额。通用状态缺乏可验证的依据时用 `unknown`，类型零值和未来新增的状态同样不可触发履约。

**异常次序**　超时、订单暂未查到和无法验证的响应均不产生失败事实。已入账后收到旧的待支付事件不回退。关闭、过期后又发现实际到账，或同一业务订单出现两笔不同的成功交易，应用保留全部资金事实并进入核对，不能再次发货。

## 5. 关单、授权、扣款、退款

先区分操作目的。关单针对未付款的交易，撤销授权释放未扣款额度，扣款确认收取已授权资金，退款退回已收资金。渠道特有的撤销、自动判断撤销或退款等操作保留专用接口，禁止自动改用另一种资金操作。

[支付宝交易撤销](alipay-barcode.md)使用 `Canceler`。`CancelResult.State` 表示本次撤销的执行结果，成功后 `Action` 区分关闭未付交易与退回已收款项。`RetryRequested` 仅提示渠道建议重试。若实际发生退款，保留原收款事实并核对退款流水。资金预授权的撤销仍属于后续独立能力。

```go
type CloseRequest struct {
    Ref            PaymentRef
    IdempotencyKey string
}

type OperationState string
type OperationResult struct {
    Account     AccountRef
    Ref         PaymentRef
    OperationID string
    State       OperationState
    RawStatus   string
    UpdatedAt   *time.Time
}

type RefundRef struct {
    Payment    PaymentRef
    CaptureID  string
    RequestID  string
    RefundID   string
}

type RefundRequest struct {
    Ref            RefundRef
    Amount         Amount
    OriginalAmount *Amount
    Reason         string
    NotifyURL      string
    IdempotencyKey string
}

type Refund struct {
    Account       AccountRef
    Ref           RefundRef
    State         OperationState
    RawStatus     string
    Amount        *Amount
    RefundedTotal *Amount
    SucceededAt   *time.Time
    UpdatedAt     *time.Time
}
```

- `OperationResult` 用于关单等简单操作，`OperationID` 为渠道返回的操作号，可空。它的成功仅说明该操作已确认。退款用独立的 `Refund`，避免同时暴露两个相互冲突的退款编号。
- 发起退款必须指定原支付、商户退款请求号 `RequestID` 和本次金额，`RefundID` 留空。按扣款退款的渠道还需要 `CaptureID`。原交易总额 `OriginalAmount` 来自已核对记录，按渠道要求传，例如微信退款。
- 查退前按产品验证定位字段。支付宝要求 `RequestID` 和原支付的 `OrderID` 或 `TradeID`，微信可按 `RequestID` 查询。若同时指定多个标识，响应与原请求的关联必须一致。
- `Refund.Amount` 为**单次**金额，`RefundedTotal` 为**原交易累计**退款额。只有累计值时，单次金额保持空，应用按退款请求号查询明细。不得用累计值直接记本次退款，也不得在乱序通知间相减猜测单次金额。

| `OperationState` | 适用情况 | 调用方处理 |
| --- | --- | --- |
| `unknown` | 无可靠结论或未知状态 | 查询，保留占用额度 |
| `pending` | 已受理或处理中 | 等通知或查操作结果 |
| `succeeded` | 该操作获得明确成功证据 | 按操作号记一次，保留后续纠正能力 |
| `failed` / `closed` | 明确失败或操作已关闭 | 确认无资金影响后释放额度 |
| `review` | 异常待人工处理 | 冻结相关额度，保留渠道原因 |
| `reversed` | 已确认的操作后来被退回或冲正 | 关联原记录另记调整，重新核对余额 |

**应用侧并发约束**　同币种下，可申请退款上限为已确认收款减已确认有效退款，再减尚未解决的退款预留。以事务或条件更新先预留再请求渠道。成功时将预留转为已退，避免两次扣减。重复请求复用同一身份与参数。超时不释放，累计金额与明细不一致、争议冻结或冲正未核实期间暂停新退款。渠道可退额度及期限还会进一步限制操作。

### 账单与差异

`Statement` 使用 `Account`、`Type` 和 `Period` 确定账户与账期。每个 `StatementLine` 表示一笔交易或资金变动，`Gross` 带方向，`Received`、`Fee` 和 `Balance` 按账单原始口径记录。退款以支付引用和单次 `RefundRequestID` 定位，资金变动以 `LineID` 定位。`Reconcile` 只比较同一范围的账单和本地流水，返回匹配数量与差异记录索引。详见[账单与对账](alipay-bills.md)。

### 后续按需增加的资金模型

| 模型 | 必要字段或关联 | 设计约束 |
| --- | --- | --- |
| `Authorization` | `PaymentRef, AuthorizationID, Amount, Remaining, ExpiresAt, State` | 多次扣款合计不超过有效授权，增额授权单独记录 |
| `CaptureRequest` / `Capture` | `AuthorizationID, RequestID, Amount, Final, CaptureID, State` | 前四项用于请求，结果保留渠道扣款号与状态。最后一次扣款可少于授权总额 |
| `VoidRequest` | `AuthorizationID, RequestID, Amount` | 按渠道区分全量和部分释放，不能默认退款 |
| `Transfer` / `Split` | `RequestID, OperationID, Source, Recipients[], Amount, State` | 转账和交易分账分别建模，包含收款方引用与金额。分账退回关联原分账 |
| `Mandate` / `Subscription` | `CustomerRef, MandateID, SubscriptionID, State, PeriodStart, PeriodEnd, CancelAtPeriodEnd` | 扣款授权和持续订阅分别管理，取消订阅不隐含退款 |
| `Invoice` | `InvoiceID, SubscriptionID, Due, Paid, PaymentRefs[], State` | 每期独立账单，可有多次支付尝试。商户套餐与权益由应用维护 |
| `Complaint` / `Dispute` | `CaseID, PaymentRef, Reason, State, DueAt, Amount` | 服务投诉与资金争议分流，扣款或退还需独立资金证据 |

表中为各领域的关联字段，实际接入时按请求与结果拆分。仅有一个渠道使用的类型先留在渠道包。

## 6. Go 接口、错误与演进

```go
type Starter interface {
    Start(context.Context, StartRequest) (CheckoutSession, error)
}
type PaymentLookup interface {
    Lookup(context.Context, PaymentRef) (PaymentSnapshot, error)
}
type Closer interface {
    Close(context.Context, CloseRequest) (OperationResult, error)
}
type Refunder interface {
    Refund(context.Context, RefundRequest) (Refund, error)
}
type RefundLookup interface {
    LookupRefund(context.Context, RefundRef) (Refund, error)
}
```

每项能力可独立实现，应用只依赖用到的接口。实现了某个接口仍要校验当前产品、账号、环境和参数组合。未支持的动作和选项在发送前明确报错，禁止静默忽略。通知另见 [EventVerifier](events.md)。

| 结果 | 对外语义 | 推荐行为 |
| --- | --- | --- |
| 本地参数错误、能力不支持 | `ErrInvalidRequest` 或拟新增的 `ErrUnsupported` | 修正参数或产品选择 |
| 未通过验签、协议或账号校验 | `ErrInvalidSignature` / `ErrInvalidResponse` | 禁止使用结果，排查配置，独立查证可能已发送的写操作 |
| 已验证的渠道 API 拒绝 | 保留类型化错误，如 `*alipay.APIError` 的 `Code/SubCode` | 按接口判断请求是否生效，不能把查询失败写成交易失败 |
| 超时、断连、取消 | 保留 `context` 或底层错误链 | 区分发送前和可能已发送。后者优先按原标识查询，禁止盲目换号重试 |
| 有效业务结果，包括明确失败或处理中 | `error == nil`，读取对应资源的状态及原始码 | 只按资金事实入账。未知新状态保留原值，禁止按成功处理 |

使用 `errors.Is/As` 保留现有错误语义。诊断信息只保留渠道、操作、请求追踪号和经过筛选的错误码。错误、日志、指标标签不能输出密钥、签名、通知原文、付款链接或买家隐私。

### 兼容路径

1. 当前 `Creator.Create`、`Querier.Query`、`NotifyVerifier.VerifyNotify` 和公开结构体保持原签名与字段。新增模型通过独立方法引入，不要求调用方一次性迁移。旧 `Payment` 只表示原交易的简化视图。
2. 支付宝已提供消息分类、退款查询、关单与退款。旧表单接口会拒绝退款、分账和无法区分的操作。旧接口仍可将单独的 `TRADE_CLOSED` 返回为 `StatusClosed`，不能据此认定原交易从未付款。
3. 迁移应用先保留历史账号配置与支付单映射，将新旧查单和支付通知汇入同一入账事务。切换时只启用一个写入路径。退款、分账和订阅由独立处理器处理。
4. [Stripe Checkout](stripe.md) 已接入托管收银台和查单。创建会话时保存 `SessionID`，查单和签名通知通过 `PaymentID` 关联 PaymentIntent，只有支付成功后才能入账。尚未落地的授权、分账、订阅等功能不要求所有实现提供占位方法。

下一篇 [消息与事件](events.md) 说明如何区分交易通知、应用网关消息、主动查询和重复投递。
