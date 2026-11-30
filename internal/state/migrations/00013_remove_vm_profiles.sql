-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

-- +goose Up
ALTER TABLE machines DROP COLUMN profile_definition_digest;
ALTER TABLE machines DROP COLUMN profile_protocol;
ALTER TABLE machines DROP COLUMN profile;
ALTER TABLE image_versions DROP COLUMN profile_build_digest;
ALTER TABLE image_versions DROP COLUMN profile_definition_digest;
ALTER TABLE image_versions DROP COLUMN profile_protocol;
ALTER TABLE image_versions DROP COLUMN profile_name;
ALTER TABLE image_versions DROP COLUMN profile_suite;

-- +goose Down
ALTER TABLE machines ADD COLUMN profile TEXT NOT NULL DEFAULT '';
ALTER TABLE machines ADD COLUMN profile_protocol INTEGER NOT NULL DEFAULT 0;
ALTER TABLE machines ADD COLUMN profile_definition_digest TEXT NOT NULL DEFAULT '';
ALTER TABLE image_versions ADD COLUMN profile_suite TEXT NOT NULL DEFAULT '';
ALTER TABLE image_versions ADD COLUMN profile_name TEXT NOT NULL DEFAULT '';
ALTER TABLE image_versions ADD COLUMN profile_protocol INTEGER NOT NULL DEFAULT 0;
ALTER TABLE image_versions ADD COLUMN profile_definition_digest TEXT NOT NULL DEFAULT '';
ALTER TABLE image_versions ADD COLUMN profile_build_digest TEXT NOT NULL DEFAULT '';
