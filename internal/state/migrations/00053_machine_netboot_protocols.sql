-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT
-- +goose Up
CREATE TABLE machine_netboot_protocols (
 machine_id TEXT NOT NULL REFERENCES machines(id) ON DELETE CASCADE,
 protocol TEXT NOT NULL,
 PRIMARY KEY (machine_id, protocol)
);
-- +goose Down
DROP TABLE machine_netboot_protocols;
