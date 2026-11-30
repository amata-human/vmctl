-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
ALTER TABLE machines ADD COLUMN pending_boot_once_network INTEGER NOT NULL DEFAULT 0 CHECK (pending_boot_once_network IN (0, 1));

-- +goose Down
ALTER TABLE machines DROP COLUMN pending_boot_once_network;
