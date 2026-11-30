-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
-- Reject corrupt legacy combinations before removing their representation.
CREATE TEMP TABLE boot_migration_validation (valid INTEGER CHECK (valid = 1));
INSERT INTO boot_migration_validation
SELECT 0 FROM machine_media_boot b JOIN machines m ON m.id=b.machine_id
LEFT JOIN machine_restarts r ON r.machine_id=m.id
WHERE (b.pending_json IS NOT NULL AND m.pending_boot_once_network=1)
OR (b.restart_json IS NOT NULL AND (r.machine_id IS NULL OR r.boot_once_network=1));
DROP TABLE boot_migration_validation;
CREATE TABLE machine_boot_settings (
    machine_id TEXT PRIMARY KEY REFERENCES machines(id) ON DELETE CASCADE,
    selection_id TEXT NOT NULL UNIQUE,
    lifetime TEXT NOT NULL CHECK (lifetime IN ('once', 'persistent')),
    option_json TEXT NOT NULL CHECK (json_valid(option_json))
);
CREATE TABLE machine_boot_intents (
    machine_id TEXT PRIMARY KEY REFERENCES machines(id) ON DELETE CASCADE,
    intent_id TEXT NOT NULL UNIQUE,
    power_operation_id TEXT,
    original_generation TEXT NOT NULL DEFAULT '',
    selection_id TEXT NOT NULL DEFAULT '',
    lifetime TEXT NOT NULL CHECK (lifetime IN ('once', 'persistent')),
    option_json TEXT NOT NULL CHECK (json_valid(option_json)),
    force INTEGER NOT NULL CHECK (force IN (0, 1)),
    accelerator TEXT NOT NULL CHECK (accelerator IN ('auto', 'kvm', 'tcg')),
    obstruction TEXT NOT NULL DEFAULT ''
);

INSERT INTO machine_boot_settings
SELECT m.id, 'legacy-setting-' || m.id, 'once',
 CASE WHEN b.pending_json IS NOT NULL
 THEN json_object('source', 'media', 'media', json(b.pending_json))
 ELSE json_object('source', 'network') END
FROM machines m LEFT JOIN machine_media_boot b ON b.machine_id = m.id
WHERE m.pending_boot_once_network = 1 OR b.pending_json IS NOT NULL;

INSERT INTO machine_boot_intents
SELECT m.id, 'legacy-intent-' || m.id, r.power_operation_id,
 CASE WHEN m.state IN ('running', 'frozen') THEN COALESCE(rt.generation, '') ELSE '' END,
 'legacy-reserved-' || m.id, 'once',
 CASE WHEN b.restart_json IS NOT NULL THEN json_object('source', 'media', 'media', json(b.restart_json))
 WHEN json_extract(b.attempt_json, '$.state') = 'uncertain' AND json_extract(b.attempt_json, '$.generation') = rt.generation
 THEN json_object('source', 'media', 'media', json_extract(b.attempt_json, '$.selection'))
 WHEN r.boot_once_network = 1 THEN json_object('source', 'network')
 ELSE json_object('source', 'disk') END,
 r.force, r.accelerator, ''
FROM machine_restarts r JOIN machines m ON m.id = r.machine_id
LEFT JOIN machine_runtimes rt ON rt.machine_id = m.id
LEFT JOIN machine_media_boot b ON b.machine_id = m.id;

-- Prepared/launching is durable evidence of an unfinished accepted start.
-- Cleaning is deliberately excluded: it can represent an explicit cancellation.
-- Legacy generations without an exact identity require operator diagnosis.
INSERT INTO machine_boot_intents
SELECT m.id, 'legacy-intent-' || m.id, NULL, '',
 CASE WHEN json_extract(b.attempt_json, '$.state') = 'uncertain' AND json_extract(b.attempt_json, '$.generation') = rt.generation
 THEN 'legacy-reserved-' || m.id ELSE COALESCE(s.selection_id, '') END, 'once',
 CASE WHEN json_extract(b.attempt_json, '$.state') = 'uncertain' AND json_extract(b.attempt_json, '$.generation') = rt.generation
 THEN json_object('source', 'media', 'media', json_extract(b.attempt_json, '$.selection'))
 ELSE COALESCE(s.option_json, json_object('source', 'disk')) END,
 0, COALESCE(rt.accelerator, 'auto'),
 CASE WHEN rt.generation = 'legacy' THEN 'legacy launch has no exact runtime generation'
 WHEN json_extract(b.attempt_json, '$.state') = 'uncertain' AND json_extract(b.attempt_json, '$.generation') = rt.generation THEN ''
 ELSE 'legacy interrupted launch has no reserved boot source' END
FROM machines m JOIN machine_runtimes rt ON rt.machine_id = m.id
LEFT JOIN machine_boot_settings s ON s.machine_id = m.id
LEFT JOIN machine_media_boot b ON b.machine_id = m.id
WHERE m.state = 'stopped' AND rt.phase IN ('prepared', 'launching')
AND NOT EXISTS (SELECT 1 FROM machine_boot_intents i WHERE i.machine_id = m.id);

DROP TABLE machine_media_boot;
DROP TABLE machine_restarts;
ALTER TABLE machines DROP COLUMN pending_boot_once_network;

-- +goose Down
-- A downgrade cannot represent generic reservations without losing intent.
SELECT json('boot intent migration cannot be downgraded safely');
