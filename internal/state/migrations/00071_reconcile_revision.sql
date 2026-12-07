-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT
-- +goose Up
ALTER TABLE machines ADD COLUMN last_observed_state TEXT;
ALTER TABLE machines ADD COLUMN desired_revision INTEGER NOT NULL DEFAULT 1;
ALTER TABLE machines ADD COLUMN reconciled_revision INTEGER NOT NULL DEFAULT 0;
ALTER TABLE machines ADD COLUMN reconcile_notify INTEGER NOT NULL DEFAULT 1;
CREATE INDEX machines_to_notify ON machines(id) WHERE reconcile_notify=1;

-- +goose StatementBegin
CREATE TRIGGER machine_desired_changed AFTER UPDATE OF desired_state,force_stop_id ON machines
WHEN OLD.desired_state IS NOT NEW.desired_state
  OR (NEW.force_stop_id IS NOT NULL AND OLD.force_stop_id IS NOT NEW.force_stop_id)
BEGIN
  UPDATE machines SET desired_revision=desired_revision+1,reconcile_notify=1 WHERE id=NEW.id;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER machine_boot_requested AFTER INSERT ON machine_boot_intents
BEGIN
  UPDATE machines SET desired_revision=desired_revision+1,reconcile_notify=1 WHERE id=NEW.machine_id;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER machine_boot_replaced AFTER UPDATE ON machine_boot_intents
WHEN OLD.intent_id IS NOT NEW.intent_id OR OLD.force IS NOT NEW.force
  OR OLD.power_operation_id IS NOT NEW.power_operation_id
BEGIN
  UPDATE machines SET desired_revision=desired_revision+1,reconcile_notify=1 WHERE id=NEW.machine_id;
END;
-- +goose StatementEnd

-- +goose Down
ALTER TABLE machines DROP COLUMN last_observed_state;
DROP TRIGGER machine_boot_replaced;
DROP TRIGGER machine_boot_requested;
DROP TRIGGER machine_desired_changed;
DROP INDEX machines_to_notify;
ALTER TABLE machines DROP COLUMN reconcile_notify;
ALTER TABLE machines DROP COLUMN reconciled_revision;
ALTER TABLE machines DROP COLUMN desired_revision;
