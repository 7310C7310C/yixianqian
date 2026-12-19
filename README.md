# 一线牵

<!-- doc-meta
owner: maintainer
status: current
last_verified: 2026-12-19
sources:
  - go.mod
-->

面向教会单身青年的网页交友平台。用户使用手机号与密码登录；资料与业务数据存 PostgreSQL，照片存私有对象存储。

## 技术栈

- 后端：Go 1.25 模块化单体
- 数据库：PostgreSQL
- 用户端：Vue 3 + Vant SPA
- 管理台：Go 服务端渲染，经用户端同源 iframe 使用；活动管理复用原生 SPA

## 快速开始

前置：Go、PostgreSQL、Python 3；照片存储需配置 S3 兼容的私有 bucket。

```sh
cp .env.example .env
# 填写 DATABASE_URL、SESSION_SECRET、对象存储等必要配置
set -a; . ./.env; set +a
make run
```

- 配置项清单：`.env.example`
- 测试账号：`make seed`
- 日常检查：`make fast`、`make ci`、`make prepush`

## 文档

规则与流程见 `AGENTS.md`，当前状态见 `docs/STATUS.md`，产品定义见 `docs/PRODUCT.md`，技术决策见 `docs/DECISIONS.md`。
