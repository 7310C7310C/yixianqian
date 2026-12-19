-- 0018: 周推荐保留期 / autovacuum 阈值 / 冗余索引清理。
--
-- 1) weekly_recommendations_archive 保存被保留期移出热表的旧周名单；
--    应用侧 GenerateWeeklyRecommendations 在事务内把 week < 上一周 的行
--    先搬到归档表再删除（只留当前周 + 上一周，上一周用于跨周轮换）。
-- 2) 对高频改删的小表调低 autovacuum 阈值，减少死元组积累
--    （staging 实测 profile_photos 19% dead / notifications 64% dead）。
-- 3) 删除已被新索引覆盖的 3 个旧索引；其余 idx_scan=0 的索引多为
--    PK/UNIQUE 约束或 v1→v2 生产迁移仍会用到的 legacy_*_uidx，暂不清理。
--
-- migration 只增不改：不修改既有表/列语义；文件内 DROP INDEX IF EXISTS 为
-- 可重复执行的冗余索引清理，只在确认替代索引存在后执行。

CREATE TABLE IF NOT EXISTS weekly_recommendations_archive (
    week text NOT NULL,
    user_id bigint NOT NULL,
    position int NOT NULL,
    target_user_id bigint NOT NULL,
    pinned_by_user_id bigint,
    created_at timestamptz NOT NULL,
    archived_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (week, user_id, position)
);

CREATE INDEX IF NOT EXISTS weekly_recommendations_archive_week_idx
    ON weekly_recommendations_archive (week);

ALTER TABLE profile_photos SET (
    autovacuum_vacuum_scale_factor = 0.05,
    autovacuum_vacuum_threshold = 50,
    autovacuum_analyze_scale_factor = 0.05,
    autovacuum_analyze_threshold = 50
);
ALTER TABLE notifications SET (
    autovacuum_vacuum_scale_factor = 0.05,
    autovacuum_vacuum_threshold = 50,
    autovacuum_analyze_scale_factor = 0.05,
    autovacuum_analyze_threshold = 50
);
ALTER TABLE sessions SET (
    autovacuum_vacuum_scale_factor = 0.05,
    autovacuum_vacuum_threshold = 50,
    autovacuum_analyze_scale_factor = 0.05,
    autovacuum_analyze_threshold = 50
);
ALTER TABLE pii_rotation SET (
    autovacuum_vacuum_scale_factor = 0.05,
    autovacuum_vacuum_threshold = 50,
    autovacuum_analyze_scale_factor = 0.05,
    autovacuum_analyze_threshold = 50
);

-- notifications_user_created_id_idx 已覆盖 (user_id, created_at DESC, id DESC)；
-- notifications_unread_idx (user_id WHERE read_at IS NULL) 覆盖未读计数；
-- likes_initiator_status_idx (initiator_id, status) 覆盖按发起人+状态的查询。
DROP INDEX IF EXISTS notifications_user_created_idx;
DROP INDEX IF EXISTS notifications_user_unread_idx;
DROP INDEX IF EXISTS likes_initiator_month_idx;
