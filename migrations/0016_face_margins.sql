-- 0016: 黑边裁切边距（相对原图比例，0~1，v1 faces.tb/lr）。
-- 旧行保持 NULL，由上传/人脸回填或 cmd/marginsbackfill 补齐。
ALTER TABLE profile_photos
    ADD COLUMN IF NOT EXISTS face_margin_top real,
    ADD COLUMN IF NOT EXISTS face_margin_bottom real,
    ADD COLUMN IF NOT EXISTS face_margin_left real,
    ADD COLUMN IF NOT EXISTS face_margin_right real;
