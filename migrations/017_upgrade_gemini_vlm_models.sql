-- 017_upgrade_gemini_vlm_models.sql
-- 升级已对新项目下线的 gemini-2.5-flash-lite / gemini-2.5-flash 默认预设为当前可用模型（仅替换默认旧模型名，保留用户已加密保存的 api_key_enc 及自定义模型）
UPDATE surveillance_vlm_config
SET model_name = 'gemini-3.5-flash-lite',
    update_time = datetime('now', '+8 hours')
WHERE provider_code = 'gemini'
  AND model_name = 'gemini-2.5-flash-lite'
  AND deleted = 0;

UPDATE surveillance_vlm_config
SET model_name = 'gemini-3-flash-preview',
    update_time = datetime('now', '+8 hours')
WHERE provider_code = 'gemini'
  AND model_name = 'gemini-2.5-flash'
  AND deleted = 0;
