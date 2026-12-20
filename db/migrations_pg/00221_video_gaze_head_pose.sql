-- PG port of 00221_video_gaze_head_pose.sql
-- +goose Up
-- Gaze / head-pose metadata on video safety events (DMS distraction scoring).
-- gaze_zone values and new event_type values are app-enforced enums.
ALTER TABLE video_safety_events ADD COLUMN gaze_zone TEXT;
ALTER TABLE video_safety_events ADD COLUMN head_yaw_deg DOUBLE PRECISION
    CHECK (head_yaw_deg IS NULL OR head_yaw_deg BETWEEN -180.0 AND 180.0);
ALTER TABLE video_safety_events ADD COLUMN head_pitch_deg DOUBLE PRECISION
    CHECK (head_pitch_deg IS NULL OR head_pitch_deg BETWEEN -90.0 AND 90.0);
ALTER TABLE video_safety_events ADD COLUMN head_roll_deg DOUBLE PRECISION
    CHECK (head_roll_deg IS NULL OR head_roll_deg BETWEEN -180.0 AND 180.0);
ALTER TABLE video_safety_events ADD COLUMN gaze_off_road_seconds DOUBLE PRECISION
    CHECK (gaze_off_road_seconds IS NULL OR gaze_off_road_seconds >= 0);
ALTER TABLE video_safety_events ADD COLUMN distraction_confidence DOUBLE PRECISION
    CHECK (distraction_confidence IS NULL OR distraction_confidence BETWEEN 0.0 AND 1.0);

-- +goose Down
ALTER TABLE video_safety_events DROP COLUMN distraction_confidence;
ALTER TABLE video_safety_events DROP COLUMN gaze_off_road_seconds;
ALTER TABLE video_safety_events DROP COLUMN head_roll_deg;
ALTER TABLE video_safety_events DROP COLUMN head_pitch_deg;
ALTER TABLE video_safety_events DROP COLUMN head_yaw_deg;
ALTER TABLE video_safety_events DROP COLUMN gaze_zone;
