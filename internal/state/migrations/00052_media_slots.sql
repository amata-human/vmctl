-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
ALTER TABLE machine_volume_attachments
ADD COLUMN media_slot INTEGER CHECK (media_slot IS NULL OR media_slot >= 0);
-- Inserted media take slots in attachment order. Before two inserted media,
-- each target held at most one, so existing media keep slot 0 and its serial.
UPDATE machine_volume_attachments SET media_slot = (
    SELECT count(*) FROM machine_volume_attachments earlier
    JOIN media_volumes media ON media.volume_id = earlier.volume_id
    WHERE earlier.machine_id = machine_volume_attachments.machine_id
      AND earlier.ordinal < machine_volume_attachments.ordinal)
WHERE volume_id IN (SELECT volume_id FROM media_volumes);
CREATE UNIQUE INDEX machine_volume_attachments_media_slot
ON machine_volume_attachments(machine_id, media_slot) WHERE media_slot IS NOT NULL;

-- +goose Down
DROP INDEX machine_volume_attachments_media_slot;
ALTER TABLE machine_volume_attachments DROP COLUMN media_slot;
