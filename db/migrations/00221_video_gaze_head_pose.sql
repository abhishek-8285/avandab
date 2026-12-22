-- +goose Up
-- 00221: Gaze / head-pose metadata on video safety events (DMS distraction scoring).
-- gaze_zone values and any new event_type values are app-enforced enums: the Go
-- domain layer validates them, while the DB keeps the 00178 event_type CHECK as is.
ALTER TABLE video_safety_events ADD COLUMN gaze_zone TEXT;
ALTER TABLE video_safety_events ADD COLUMN head_yaw_deg REAL
    CHECK (head_yaw_deg IS NULL OR head_yaw_deg BETWEEN -180.0 AND 180.0);
ALTER TABLE video_safety_events ADD COLUMN head_pitch_deg REAL
    CHECK (head_pitch_deg IS NULL OR head_pitch_deg BETWEEN -90.0 AND 90.0);
ALTER TABLE video_safety_events ADD COLUMN head_roll_deg REAL
    CHECK (head_roll_deg IS NULL OR head_roll_deg BETWEEN -180.0 AND 180.0);
ALTER TABLE video_safety_events ADD COLUMN gaze_off_road_seconds REAL
    CHECK (gaze_off_road_seconds IS NULL OR gaze_off_road_seconds >= 0);
ALTER TABLE video_safety_events ADD COLUMN distraction_confidence REAL
    CHECK (distraction_confidence IS NULL OR distraction_confidence BETWEEN 0.0 AND 1.0);

-- +goose Down
ALTER TABLE video_safety_events DROP COLUMN distraction_confidence;
ALTER TABLE video_safety_events DROP COLUMN gaze_off_road_seconds;
ALTER TABLE video_safety_events DROP COLUMN head_roll_deg;
ALTER TABLE video_safety_events DROP COLUMN head_pitch_deg;
ALTER TABLE video_safety_events DROP COLUMN head_yaw_deg;
ALTER TABLE video_safety_events DROP COLUMN gaze_zone;
