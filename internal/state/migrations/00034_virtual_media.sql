-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
CREATE UNIQUE INDEX power_bindings_bmc_target
ON power_bindings(bmc_machine_id, target_machine_id);

CREATE TABLE media_volumes (
    volume_id TEXT PRIMARY KEY REFERENCES volumes(id) ON DELETE CASCADE,
    content_sha256 TEXT NOT NULL CHECK (
        length(content_sha256) = 64 AND
        content_sha256 NOT GLOB '*[^0-9a-f]*'
    ),
    bmc_machine_id TEXT NOT NULL,
    target_machine_id TEXT NOT NULL,
    FOREIGN KEY (bmc_machine_id, target_machine_id)
        REFERENCES power_bindings(bmc_machine_id, target_machine_id)
        ON UPDATE RESTRICT ON DELETE RESTRICT
);
CREATE INDEX media_volumes_owner
ON media_volumes(bmc_machine_id, target_machine_id, volume_id);

-- +goose Down
DROP TABLE media_volumes;
DROP INDEX power_bindings_bmc_target;
