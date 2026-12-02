# 按项目统计模型费用

调用方在生成请求中带上 `X-Project-Id`，即可按项目归集同一调用账户的消费与退款。该标签由调用方填写，仅用于内部统计。鉴权与扣费仍使用请求原有的调用身份。

## 标记一次生成

在原有模型请求上增加一行请求头即可，无需预先登记项目。

```http
X-Project-Id: project-film-42
```

标签区分大小写，最多 128 个 ASCII 字符，可用字母、数字和 `._:-`。省略或留空均归入「未标记」。重复请求头或非法字符返回 HTTP 400。网关读取后移除该请求头。异步任务在提交时保存标签，之后的补扣和退款沿用原项目。接入多个 Asset Hub 部署时，调用方应约定稳定且互不冲突的标签。[中转接口定义](openapi/relay.json)

## 查询净消耗

以下命令使用面板登录令牌或 PAT。`NEW_API_URL` 为部署地址，`PANEL_TOKEN` 为相应账户的面板令牌。

```bash
# 管理员查询所有账户在该项目的净消耗
curl -G "$NEW_API_URL/api/log/project/stat" \
  -H "Authorization: Bearer $PANEL_TOKEN" \
  --data-urlencode 'project_id=project-film-42'

# 成员查询自己尚未标记项目的消费
curl -G "$NEW_API_URL/api/log/self/project/stat" \
  -H "Authorization: Bearer $PANEL_TOKEN" \
  --data-urlencode 'project_id='
```

`project_id` 必须传一次。可加 `start_timestamp`、`end_timestamp` 指定起止 Unix 秒，两端均包含。个人查询沿用部署设置的日志查询期限。成功响应示例如下。

```json
{"success":true,"message":"","data":{"project_id":"project-film-42","quota":25}}
```

`quota` 的单位是 New API 原始额度。假设所选时段记录了 30 额度消费和 5 额度退款，返回值为 25。退款按其入账时间统计，单查退款日可能得到负数。统计范围只包含保留的消费与退款日志，部署需启用消费日志记录。无匹配日志时返回 0。升级前的记录归入「未标记」。[管理接口定义](openapi/api.json)
