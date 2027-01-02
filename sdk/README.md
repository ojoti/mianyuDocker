# 服务端 SDK

三种客户端对接相同的 `/api/v1`。Python 使用标准库，PHP 使用 HTTP 流（需启用 `allow_url_fopen` 和 HTTPS 的 OpenSSL 支持），Go 使用标准库。源码随当前版本交付，未发布到 PyPI 或 Packagist。请从各 SDK 子目录引入；Go 包在此仓库的 `sdk/go`。

## 接入约定

传入站点根地址，不带 `/api/v1`、用户名、路径、查询参数。生产只允许 HTTPS；本机 `127.0.0.1`、`localhost`、`[::1]` 允许 HTTP。客户端不跟随重定向。服务端注入 `MIANYU_ORIGIN`、`API_PROJECT_ID`、`API_CLIENT_ID`、`API_CLIENT_SECRET`。按业务所需签发最小权限；不使用控制台管理员密码。客户端缓存令牌，提前 30 秒刷新，收到 `401` 后丢弃旧令牌。请求异常不会自动重新提交订单或生成新键。

对每笔写入提前持久化唯一幂等键和精确请求体，示例中的 `job-42`、`payment-42` 必须换成自己的业务标识。仅在重复同一请求时复用同一键。键限制为 1 至 128 个不含空格的可见 ASCII 字符。`sso` 不需要键，必须使用服务端已经验证的客户 ID。不要记录或缓存一次性登录地址、令牌或客户端密钥。

`create` 创建临时环境；`provision` 按已付款订单创建环境，**两者不要重复调用**。示例请求由 [环境接口](../docs/api/environment-api.md) 和 [订单接口](../docs/commerce.md) 定义，返回的是解码后的 JSON 对象。`wait` 轮询约每两秒一次，默认最多十分钟；`FAILED` 和 `CANCELED` 也会返回操作对象，必须检查 `status`。超时后继续查原 `operationId`，而非重新开通。

## Python

将 `sdk/python` 加入业务项目的模块搜索路径。例：按 0.5 核、512 MiB 创建 1 小时的 Nginx 环境。

```python
import os
from mianyu import Client, APIError

env = os.environ
client = Client(env["MIANYU_ORIGIN"], env["API_PROJECT_ID"],
                env["API_CLIENT_ID"], env["API_CLIENT_SECRET"])
try:
    accepted = client.create({
        "name": "web-42", "templateId": "tpl_nginx",
        "resources": {"requests": {"cpuMilli": 500, "memoryMiB": 512},
                      "limits": {"cpuMilli": 500, "memoryMiB": 512, "pids": 256}},
        "lifecycle": {"ttlSeconds": 3600}
    }, "job-42")
    op = client.wait(accepted["operationId"])
    if op["status"] == "SUCCEEDED":
        current = client.environment(accepted["environmentId"])
        print(current["status"]["endpoints"])
    else:
        print(op["status"], op.get("error", {}).get("code"))
except APIError as error:
    print(error.status, error.code, error.request_id)
```

## PHP

从项目根目录运行。请预先启用 `small` 套餐和 `alex` 客户。

```php
<?php
require 'sdk/php/Client.php';
$client = new Mianyu\Client(getenv('MIANYU_ORIGIN'), getenv('API_PROJECT_ID'),
                            getenv('API_CLIENT_ID'), getenv('API_CLIENT_SECRET'));
try {
    $accepted = $client->provision([
        'orderId' => 'invoice-42', 'userId' => 'alex', 'productId' => 'small'
    ], 'payment-42');
    $op = $client->wait($accepted['operationId']);
    if ($op['status'] !== 'SUCCEEDED') {
        throw new RuntimeException($op['status']);
    }
    $order = $client->order('invoice-42');
} catch (Mianyu\APIError $error) {
    error_log($error->status . ' ' . $error->apiCode . ' ' . $error->requestId);
}
```

## Go

在模块内使用 `import mianyu "github.com/ojoti/mianyuDocker/sdk/go"`。示例为已确认收款的订单续费，另需导入 `context`、`fmt`、`os`、`time`。

```go
func renew() error {
    c, err := mianyu.New(os.Getenv("MIANYU_ORIGIN"), os.Getenv("API_PROJECT_ID"),
        os.Getenv("API_CLIENT_ID"), os.Getenv("API_CLIENT_SECRET"))
    if err != nil { return err }
    ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
    defer cancel()
    result, err := c.Renew(ctx, "invoice-42", 30, "payment-43")
    if err != nil { return err }
    fmt.Println(result["expiresAt"])
    return nil
}
```

Go 的 JSON 数值使用 `json.Number`，通过 `Int64()` 取版本号。API 错误通过 `errors.As` 识别 `*mianyu.APIError`，包含 `Status`、`Code`、`RequestID` 和 `Retryable`。网络和超时错误由各语言的底层客户端返回或抛出。

## 方法

Python 和 PHP 方法名一致；Go 方法首字母大写，`SSO` 全大写，第一个参数为 `context.Context`。Go 的 `Change` 始终传入 `revision`（不需要时填 `0`）。字段与完整 API 定义一致，不做 CPU 单位自动换算。

| 方法 | 用途 |
| --- | --- |
| `create(payload, key)`、`environment(id)` | 开通临时环境、读取完整详情 |
| `change(id, action, payload, key, revision)` | 启停、重启、删除：`start`、`stop`、`restart`、`delete`；`update`、`ports`、`reinstall` 必须传详情中的正整数 `revision` 以生成 `If-Match` |
| `operation(id)`、`wait(id)` | 单次查询、等待异步结果 |
| `provision(payload, key)`、`order(id)` | 按套餐下单、查单 |
| `renew(id, days, key)` | 确认付款后续费，天数 1 至 3650 |
| `adjust(id, change, key)` | 例如 `{"action":"add-traffic","gib":10}`；变更套餐返回 `operationId` 时继续轮询 |
| `sso(userId)` | 为当前已验证客户生成一次性登录链接 |

在仓库根目录运行 `go test -v ./sdk/go`，用同一个本地 HTTP 夹具测试三种语言的 OAuth、令牌复用、续费、幂等键、版本校验、重定向和错误处理。缺少 PHP 或 Python 时对应子测试会跳过，夹具不接触真实凭据、订单或 Docker。
