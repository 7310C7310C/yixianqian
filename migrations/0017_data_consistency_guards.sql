-- 0017: 数据一致性护栏。
--
-- 1) 通知 event_key 唯一：social/message 通知以 payload.event_key 标识单次事件，
--    旧实现用 NOT EXISTS 判断，并发下可写出重复行。先清理历史重复（按 user_id +
--    payload.event_key 保留最早 id；NULL/缺 key 的行不参与去重），再建唯一索引；
--    PostgreSQL 唯一索引中 NULL 互不相等，所以没有 event_key 的通知仍可多行。
-- 2) 活动报名人数容量约束：新增 NOT VALID CHECK，只校验此后写入/更新的行，不扫描
--    历史数据；应用层 UpdateActivity 已在事务锁内校验 max_signup >= current_signup。
--
-- 只增不改；普通 CREATE INDEX（migration runner 在事务内执行）。staging 通知表
-- 量小；生产大表如需避免锁窗口，另走手工 CREATE INDEX CONCURRENTLY 窗口。

DELETE FROM notifications
 WHERE id IN (
   SELECT id FROM (
     SELECT id,
            row_number() OVER (
              PARTITION BY user_id, payload->>'event_key'
              ORDER BY id
            ) AS rn
       FROM notifications
      WHERE payload ? 'event_key'
        AND payload->>'event_key' IS NOT NULL
   ) dup
    WHERE rn > 1
 );

CREATE UNIQUE INDEX IF NOT EXISTS notifications_user_event_key_uidx
    ON notifications (user_id, (payload->>'event_key'));

ALTER TABLE activities
    DROP CONSTRAINT IF EXISTS activities_signup_capacity_check;
ALTER TABLE activities
    ADD CONSTRAINT activities_signup_capacity_check
    CHECK (current_signup >= 0 AND (max_signup <= 0 OR current_signup <= max_signup))
    NOT VALID;
