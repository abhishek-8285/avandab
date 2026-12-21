-- PG port of 00230_vehicle_commands_lockdown_types.sql
-- +goose Up
-- vehicle_commands.command_type gains LOCKDOWN/UNLOCK so the partial unique
-- index from 00223 actually matches lockdown rows.
ALTER TABLE vehicle_commands DROP CONSTRAINT IF EXISTS vehicle_commands_command_type_check;
ALTER TABLE vehicle_commands ADD CONSTRAINT vehicle_commands_command_type_check
    CHECK (command_type IN ('E_STOP', 'HOLD_POSITION', 'RESUME_MISSION', 'SET_SPEED_LIMIT', 'REROUTE', 'RETURN_TO_BASE', 'LOCKDOWN', 'UNLOCK'));

-- +goose Down
-- Map the widened types back to the legacy physical commands; request_mode
-- keeps the real intent.
UPDATE vehicle_commands
SET command_type = CASE command_type WHEN 'LOCKDOWN' THEN 'E_STOP' WHEN 'UNLOCK' THEN 'RESUME_MISSION' ELSE command_type END
WHERE command_type IN ('LOCKDOWN', 'UNLOCK');
ALTER TABLE vehicle_commands DROP CONSTRAINT IF EXISTS vehicle_commands_command_type_check;
ALTER TABLE vehicle_commands ADD CONSTRAINT vehicle_commands_command_type_check
    CHECK (command_type IN ('E_STOP', 'HOLD_POSITION', 'RESUME_MISSION', 'SET_SPEED_LIMIT', 'REROUTE', 'RETURN_TO_BASE'));
