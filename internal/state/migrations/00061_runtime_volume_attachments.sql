-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT
-- +goose Up
ALTER TABLE machine_runtimes ADD COLUMN volume_attachments TEXT CHECK (volume_attachments IS NULL OR json_valid(volume_attachments));
-- +goose Down
ALTER TABLE machine_runtimes DROP COLUMN volume_attachments;
