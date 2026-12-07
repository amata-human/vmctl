-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT
-- +goose Up
-- Existing reservations have no recorded admission revision. Finish their boot
-- normally and let the next reconcile acknowledge the current revision.
ALTER TABLE machine_boot_intents ADD COLUMN reconcile_revision INTEGER;
DROP TRIGGER machine_boot_requested;
DROP TRIGGER machine_boot_replaced;
-- +goose StatementBegin
CREATE TRIGGER machine_boot_requested AFTER INSERT ON machine_boot_intents
BEGIN
  UPDATE machines SET desired_revision=desired_revision+1,reconcile_notify=1 WHERE id=NEW.machine_id;
  UPDATE machine_boot_intents SET reconcile_revision=(SELECT desired_revision FROM machines WHERE id=NEW.machine_id) WHERE machine_id=NEW.machine_id;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER machine_boot_replaced AFTER UPDATE ON machine_boot_intents
WHEN OLD.intent_id IS NOT NEW.intent_id OR OLD.force IS NOT NEW.force
  OR OLD.power_operation_id IS NOT NEW.power_operation_id
BEGIN
  UPDATE machines SET desired_revision=desired_revision+1,reconcile_notify=1 WHERE id=NEW.machine_id;
  UPDATE machine_boot_intents SET reconcile_revision=(SELECT desired_revision FROM machines WHERE id=NEW.machine_id) WHERE machine_id=NEW.machine_id;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER machine_boot_requested;
DROP TRIGGER machine_boot_replaced;
ALTER TABLE machine_boot_intents DROP COLUMN reconcile_revision;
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
