# 支付宝环境与证书配置

[直连商户](alipay.md) · [服务商应用](alipay-isv.md) · [本地沙箱示例](../examples/alipay/main.go)

环境、网关协议和验签方式可以分别选择。默认值为沙箱、V2 和普通公钥。生产网关路由与签验签逻辑已用离线测试核对，尚未使用真实支付宝证书、商户沙箱或生产交易验证。启用生产配置会向真实网关发起请求。

## 1. 选择环境

| 环境 | V2 网关 | V3 基址 | 商户授权域名 |
| --- | --- | --- | --- |
| `alipay.Sandbox` 或零值 | `https://openapi-sandbox.dl.alipaydev.com/gateway.do` | `https://openapi-sandbox.dl.alipaydev.com` | `openauth.alipaydev.com` |
| `alipay.Production` | `https://openapi.alipay.com/gateway.do` | `https://openapi.alipay.com` | `openauth.alipay.com` |

`New` 和 `NewWithProtocol` 固定使用沙箱。直连商户用 `NewWithOptions`，服务商用 `NewISV`。显式设置 `Environment: alipay.Production` 才会选择生产网关。环境字符串只接受 `sandbox`、`production` 和空值，应用不应将非法配置静默转换为空值。客户端不会跟随网关重定向或自动切换环境。

生产网关对照[支付宝正式环境说明](https://aipay.alipay.com/article/3232)、[Java V3 客户端](https://github.com/alipay/alipay-sdk-java-all/blob/master/v3/src/main/java/com/alipay/v3/ApiClient.java#L71)与[商家授权流程](https://developer.alibaba.com/docs/doc.htm?articleId=105193&docType=1&treeId=193)。沙箱 V3 主机仍需通过真实商户联调确认，详见[协议版本说明](alipay.md)。

- 在每个环境分别配置应用、密钥、商户、授权回调和交易通知。业务系统应为沙箱和生产分开存储订单与授权。
- `AccountRef`、`Grant` 和 `GrantInfo` 均携带环境。`Merchant`、`Refresh`、`Notifications` 拒绝跨环境绑定。历史 `Grant` 缺少环境时仅可用于沙箱。`QueryGrant` 直接接收原始令牌，请按令牌所属环境选择客户端。
- SDK 不根据应用号、裸令牌或证书推断环境。不要把沙箱凭据传给生产客户端。移动 SDK 应显式使用同一环境。

## 2. 选择验签方式

普通公钥模式在 `Config` 或 `ISVConfig` 中提供 `PrivateKey` 和 `AlipayPublicKey`。使用证书模式时保留应用私钥，省略 `AlipayPublicKey`，提供下面三组证书。两种验签方式互斥。

| 数据 | 常用文件 | 作用 |
| --- | --- | --- |
| `Certificates.App` | `appPublicCert.crt` | 单张应用签名证书，公钥必须匹配应用私钥 |
| `Certificates.Alipay` | `alipayPublicCert.crt` | 支付宝验签证书，轮换期间可以同时装入多张 |
| `Certificates.Root` | `alipayRootCert.crt` | 可信 CA 包，按文件顺序生成根证书序列号 |

每组可以是单张 DER 或包含一个或多个 `CERTIFICATE` 块的 PEM。应用和支付宝证书有中间 CA 时，把中间证书附在对应的 PEM 中。使用从开放平台获取并核对来源的文件。将密钥和证书保存在仓库之外，服务进程仅需读权限。

### 直连商户

```go
certs, err := alipay.LoadCertificates(appCertPath, alipayCertPath, rootCertPath)
if err != nil {
    return err
}
client, err := alipay.NewWithOptions(alipay.Config{
    AppID: appID, SellerID: sellerID, PrivateKey: appPrivateKey,
}, alipay.Options{
    Environment:  alipay.Sandbox,
    Protocol:     alipay.V3,
    Certificates: certs,
})
if err != nil {
    return err
}
// 使用 client.StartQR、client.Lookup 等接口。
```

普通公钥接入生产环境时，将 `Certificates` 留空，在 `Config` 中填写同一生产应用的 `AlipayPublicKey`，将 `Options.Environment` 设为 `alipay.Production`。这项设置与是否选择 V3 无关。

### 服务商与内存加载

```go
isv, err := alipay.NewISV(alipay.ISVConfig{
    AppID:       isvAppID,
    PrivateKey:  isvPrivateKey,
    Environment: alipay.Sandbox,
    Protocol:    alipay.V2,
    Certificates: &alipay.Certificates{
        App:    appCertBytes,
        Alipay: alipayCertBytes,
        Root:   rootCertBytes,
    },
})
if err != nil {
    return err
}
// 使用 isv.AuthorizationURL 或 isv.Merchant。
```

服务商使用自己的应用证书和私钥，商户通过应用授权区分。证书模式不改变服务商的下单产品范围，详见[代商户交易](alipay-isv.md)。

## 3. 校验证书及轮换

`LoadCertificates` 仅读取文件。构造客户端和调用 `ReloadCertificates` 时，SDK 会检查证书链、有效期、签名用途、RSA 公钥长度、私钥匹配和重复序列号。只信任配置的根证书和明确提供的支付宝签名证书。应用与支付宝使用不同的 RSA 密钥，至少 2048 位。每次签名和验签还会检查已验证证书链的有效期。

1. 在旧证书到期前，准备新旧两张有效的支付宝签名证书。将两个完整 PEM 块用换行连接，同时保留需要的中间证书及可信根。
2. 重新读取整套证书，直连调用 `client.ReloadCertificates(*next)`，服务商调用 `isv.ReloadCertificates(*next)`。更新失败时继续使用原配置。成功后，已有的商户客户端及历史通知验证器会使用新配置。单个商户不能替换服务商的共享证书。
3. 新证书生效后核对实际回调和在途请求，确认可以移除旧证书时再次加载仅含新证书的配置。更换应用私钥时应重新构造客户端。证书文件修改后需主动调用重载接口。

每个进程独立更新。SDK 不监听文件、不在线下载未知证书，也不执行在线吊销查询。遇到未知序列号、过期或验签失败时保留原订单，先核对开放平台的证书和交易状态，避免重复付款或退款。

## 4. 协议差异

| 场景 | 请求或通知字段 | 验签约束 |
| --- | --- | --- |
| [V2 交易与页面支付](https://github.com/alipay/alipay-sdk-java-all/blob/master/v2/src/main/java/com/alipay/api/AbstractAlipayClient.java#L825-L836) | `app_cert_sn` 和 `alipay_root_cert_sn` 参与表单签名 | 同步响应从外层 `alipay_cert_sn` 选取证书，对原始业务节点验签。缺少序列号时拒绝 |
| [V3 服务端接口](https://github.com/alipay/alipay-sdk-java-all/blob/master/v3/src/main/java/com/alipay/v3/util/AlipayConfigUtil.java#L111-L131) | `Authorization` 中的 `app_cert_sn` 参与签名，另发 `Alipay-Root-Cert-Sn` 请求头 | 从[响应头](https://github.com/alipay/alipay-sdk-java-all/blob/master/v3/src/main/java/com/alipay/v3/ApiClient.java#L891-L900)读取 `Alipay-Sn`，原始正文参与验签 |
| [交易通知及应用网关表单](https://github.com/alipay/alipay-sdk-java-all/blob/master/v2/src/main/java/com/alipay/api/internal/util/AlipaySignature.java#L513-L524) | 非空 `alipay_cert_sn` 参与通知验签 | 仍需核对应用和商户归属，具体流程见[通知与事件](events.md) |

V3 响应和异步表单省略证书序列号时，只尝试已配置且仍有效的支付宝验签证书。显式提供的序列号为空、重复、未知或与签名不符时拒绝。根证书序列号按[官方 Java SDK 的顺序和 RSA 筛选规则](https://github.com/alipay/alipay-sdk-java-all/blob/master/v3/src/main/java/com/alipay/v3/util/AntCertificationUtil.java#L246-L283)生成，仅用于协议标识。交易签验使用 RSA2。

## 5. 离线验证

```sh
go test -count=1 ./...
go test -race -count=1 ./alipay
go vet ./...
```

测试使用临时 CA 和密钥，拦截所有模拟网关请求。覆盖直连、服务商、两套协议、证书轮换及环境隔离。实际商户验收请先完成[沙箱交易清单](alipay.md)，再按需安排生产验证。
