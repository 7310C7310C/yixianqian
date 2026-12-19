-- 0019: 0018 的归档表由迁移连接（root）创建，staging 应用角色 yxq 需要写权限。
-- 迁移在 root 连接上运行；仅当 yxq 角色存在时把归档表（含索引）owner 交给 yxq。
-- CI/本地测试库没有 yxq 角色时保持当前 owner，不影响测试与新建环境。

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'yxq') THEN
    ALTER TABLE weekly_recommendations_archive OWNER TO yxq;
  END IF;
END $$;
