-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
ALTER TABLE machine_device_bindings ADD COLUMN pci_address TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE machine_device_bindings DROP COLUMN pci_address;
