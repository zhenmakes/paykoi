# 支付宝账单下载与对账

[直连接入](alipay.md) · [服务商接入](alipay-isv.md) · [离线示例](../examples/alipaybill/main.go)

PayKoi 可以查询账单地址、下载文件、解析明细，并与本地记录逐笔比较。对账不会写数据库、发放权益、补单或退款。当前使用自造数据和模拟网关验证，真实商家文件格式和权限仍待联调。

## 先运行示例

在仓库根目录执行 `go run ./examples/alipaybill`。示例无需密钥，也不会发出网络请求。示例中一个订单先后退款两次，第二次在账单中为 1.50 元，本地记为 1.00 元。另一个订单只出现在支付宝账单。

```text
已匹配 2 笔，差异 2 组
amount_mismatch  账单索引 [2]  本地索引 [2]
missing_local  账单索引 [3]  本地索引 []
```

索引从 0 开始，指向解析后的 `Lines`，与文件中的物理行号无关。一个差异组可以包含多条重复流水。

## 选择账单

| 用途 | 类型 | 本地记录 | 主要核对依据 |
| --- | --- | --- | --- |
| 每笔收款、退款 | `alipay.TradeBill` 对应 `trade` | 成功支付和逐笔成功退款 | 商户订单号或支付宝交易号，退款另需退款请求号 |
| 账户资金变化 | `alipay.FundBill` 对应 `signcustomer` | 账户的实际收支流水 | 账务流水号、带方向的收支金额，可选余额 |

同一次支付可能产生多个资金变动。请分别核对两类账单，不要把交易金额与账户余额变化相加。可参考[支付宝账单字段说明](https://aipay.alipay.com/article/3269)。本版范围为人民币账单，未包含营销、直付通二级商户或结算批次账单。

## 通过 API 下载

使用直连客户端或 `isv.Merchant(ctx, grant)` 返回的商家客户端。客户端沿用已有的[环境、协议和验签配置](alipay-certificates.md)。应用需具有[账单下载权限](https://aipay.alipay.com/article/4144)。

```go
req := alipay.BillRequest{
    Type: alipay.TradeBill,
    Date: "2025-01-02", // 月账单使用 "2025-01"
}
statement, err := client.DownloadBill(ctx, req)
if err != nil {
    return err
}
report, err := paykoi.Reconcile(statement, local)
if err != nil {
    return err
}
```

`local` 是应用独立选取的 `paykoi.Statement`。先核对账户和账期，再从本地业务系统读取流水。不要把刚下载的明细直接复制为本地记录。完整示例见[源码](../examples/alipaybill/main.go)。

- 按北京时间选择已结束的自然日或自然月。在线查询限制为近六年。日账单通常次日生成，月账单通常次月 3 日生成，特殊情况可能延迟，详见[支付宝下载接口](https://aipay.alipay.com/docs/vibe-pay/ai-web-app-payment-qianyi/api-list/alipay-data-dataservice-bill-downloadurl-query.html)。
- [V2 请求](https://github.com/alipay/alipay-sdk-java-all/blob/master/v2/src/main/java/com/alipay/api/domain/AlipayDataDataserviceBillDownloadurlQueryModel.java)使用表单，[V3 请求](https://github.com/alipay/alipay-sdk-php-all/blob/master/v3/docs/Api/AlipayDataDataserviceBillDownloadurlApi.md)使用 GET。两者都请求 `secure=true`。SDK 验证网关响应后立即使用临时链接，链接有效期短，不缓存、不打印。文件下载只接受 `https://dwbillcenter.alipay.com/downloadBillFile.resource`，不跟随重定向，不转发授权令牌。遇到其他下载域名或 HTTP 链接会报错。
- 账单可能覆盖签约商家名下多项业务。应按实际覆盖范围准备本地流水。某个应用未记录的交易需要先核对来源。服务商应分别存放每家商户的文件和报告。
- 下载地址含 `pid` 或 `userId` 时，SDK 校验其与当前收款商户的对应关系。`userId` 兼容[历史链接](https://developer.aliyun.com/article/707638)中的 PID 加 `0156` 格式。
- [历史沙箱说明](https://developer.aliyun.com/article/707638)记录了沙箱只提供空模板的情况。沙箱返回的模板无法证明真实交易对账通过。

## 保存或离线导入

需要留存原始文件时，用 `file, err := client.DownloadBillFile(ctx, req)` **代替**直接调用 `DownloadBill`。成功后将 `file.Data` 与账户、请求和 `FileCode` 分别安全保存，再调用 `file.Parse(ctx)`。`Data` 默认不参与 JSON 序列化，原始账单可能包含买家信息。不要记录下载地址、完整文件、整行数据或令牌。

已有可信 ZIP 或 CSV 时可以完全离线解析。账户和账期从归档系统读取。

```go
file := alipay.BillFile{
    Account: savedAccount,
    Request: alipay.BillRequest{Type: alipay.FundBill, Date: "2025-01"},
    Data:    archivedBytes,
}
statement, err := file.Parse(ctx)
if err != nil {
    return err
}
```

离线解析不会对调用方提供的文件进行来源认证。SDK 校验可识别的商户号、日期范围、表头和金额格式。缺失元数据时，应用仍需自行确认文件归属。历史归档解析不受六年查询限制。

- 支持 UTF-8、UTF-8 BOM、GBK 和 GB18030。按表头读取带引号的 CSV，保留业务单号前导零。ZIP 在内存中读取，合并多个明细文件，跳过说明和可识别的汇总内容。
- 原始文件上限为 32 MiB，ZIP 最多 64 个条目，参与解析的 CSV 解压后合计最多 64 MiB，合并后最多 20 万条明细。解码后的单条 CSV 记录最多 256 KiB、512 列。超限、损坏或无法解析明细时整次失败。
- 若明细文件标注起止日期，日期须与所选日或月的边界一致。支持同账期分片。按日拆分且分别标注日期的文件应逐日解析，不能把单日文件当作整月账单。
- 有效表头可以没有数据行。若支付宝返回 `EMPTY_DATA_WITH_BILL_FILE`，解析仍要求存在有效明细文件且没有业务数据。空响应、仅汇总文件、验签失败、申请失败和超时都不能当作已核平的空账单。

## 如何比较

`paykoi.Reconcile(statement, local)` 要求两个 `Statement` 的完整 `AccountRef`、`Type`、`Period` 一致，包含沙箱或生产环境及服务商授权应用号。账户或周期不一致返回 `paykoi.ErrInvalidRequest`。报告及明细类型见[公共模型](../statement.go)和[对账实现](../reconcile.go)。

| 明细 | 填写方式 |
| --- | --- |
| `Kind` 与 `Gross` | `StatementPayment` 为正，`StatementRefund` 为负，`StatementFund` 收入为正、支出为负。金额单位为分。每笔退款单独填写，禁止用累计退款额代替 |
| `Ref` 与 `RefundRequestID` | 交易至少要有一个可共同核验的订单号或交易号。双方均提供的引用必须相符。退款还要有对应的单次退款请求号 |
| `LineID` | 资金流水的账务流水号。不要把同一笔交易的多笔资金变动合并 |
| `Received`、`Fee`、`Balance` | 保留账单原始正负号。仅比较本地明确填写的字段。`nil` 表示本地不核对此项，显式零金额会参与比较 |
| `RawType` 与 `OccurredAt` | 保留业务分类及可识别的时间，时间转换为 UTC。两者供复核，不作为匹配键 |

| 差异 | 建议处理 |
| --- | --- |
| `missing_local` | 检查其他应用、延迟入账、回调与主动查询记录 |
| `missing_statement` | 检查账期、商户归属和渠道交易结果 |
| `duplicate` | 查看这一组的全部索引，核实重复导入或重复记账 |
| `reference_mismatch` | 检查订单号、交易号及关联标识冲突 |
| `amount_mismatch` | 逐项比较金额、币种、收支方向及本地要求的可选金额 |
| `unresolved` | 未识别的业务、缺少退款请求号或定位依据不足，交由人工核查 |

`Matched` 只统计一对一且满足上述检查的记录。差异报告不会按金额猜测缺失的单号，也不自动冲销差额。
