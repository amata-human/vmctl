-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT
-- +goose Up
ALTER TABLE machines ADD COLUMN qemu_runtime TEXT;
ALTER TABLE machine_runtimes ADD COLUMN qemu_runtime TEXT;

-- +goose Down
ALTER TABLE machine_runtimes DROP COLUMN qemu_runtime;
ALTER TABLE machines DROP COLUMN qemu_runtime;
