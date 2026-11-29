# AstraScheduleServerGo
使用 Golang 编写的 AstraSchedule 后端服务，亦适用于 Serverless

## SaaS 升级：结束横幅与明日课表预览

SQLite 启动时会自动迁移，无需手动建列。使用 MySQL 且跳过自动迁移（例如 `GIN_MODE=release`）的部署，请在切换到新版服务前备份数据库，并在目标库执行 `SHOW COLUMNS FROM client_configs;`。

如果以下四列均不存在，执行一次下面的 DDL；如果只有部分缺失，只保留缺列对应的 `ADD COLUMN` 子句，不要删除或重建已有列。

```sql
ALTER TABLE client_configs
    ADD COLUMN end_banner_text LONGTEXT NULL,
    ADD COLUMN preview_prompt_tomorrow LONGTEXT NULL,
    ADD COLUMN preview_prompt_crossday LONGTEXT NULL,
    ADD COLUMN preview_prompt_weekend LONGTEXT NULL;
```

再次执行 `SHOW COLUMNS FROM client_configs;`，确认四列均存在后再升级应用。无需回填历史数据。
