-- SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
-- SPDX-License-Identifier: MIT

ALTER TABLE media_volumes RENAME TO legacy_bmc_media_volumes;
DROP INDEX media_volumes_owner;

CREATE TABLE media_volumes (
    volume_id TEXT PRIMARY KEY NOT NULL REFERENCES volumes(id) ON DELETE CASCADE,
    content_sha256 TEXT NOT NULL CHECK (
        length(content_sha256) = 64 AND content_sha256 NOT GLOB '*[^0-9a-f]*'
    ),
    target_machine_id TEXT NOT NULL REFERENCES machines(id) ON UPDATE RESTRICT ON DELETE RESTRICT,
    UNIQUE (volume_id, target_machine_id)
);

CREATE TABLE bmc_media_volumes (
    volume_id TEXT PRIMARY KEY NOT NULL,
    target_machine_id TEXT NOT NULL,
    bmc_machine_id TEXT NOT NULL,
    FOREIGN KEY (volume_id, target_machine_id)
        REFERENCES media_volumes(volume_id, target_machine_id)
        ON UPDATE RESTRICT ON DELETE CASCADE DEFERRABLE INITIALLY DEFERRED,
    FOREIGN KEY (bmc_machine_id, target_machine_id)
        REFERENCES power_bindings(bmc_machine_id, target_machine_id)
        ON UPDATE RESTRICT ON DELETE RESTRICT
);
CREATE INDEX bmc_media_volumes_owner
ON bmc_media_volumes(bmc_machine_id, target_machine_id, volume_id);

CREATE TABLE device_media_volumes (
    volume_id TEXT PRIMARY KEY NOT NULL,
    target_machine_id TEXT NOT NULL UNIQUE,
    device_id TEXT NOT NULL REFERENCES virtual_devices(id) ON UPDATE RESTRICT ON DELETE RESTRICT,
    device_port TEXT NOT NULL CHECK (device_port <> ''),
    device_binding_id TEXT NOT NULL CHECK (device_binding_id <> ''),
    device_epoch TEXT NOT NULL CHECK (device_epoch <> ''),
    FOREIGN KEY (volume_id, target_machine_id)
        REFERENCES media_volumes(volume_id, target_machine_id)
        ON UPDATE RESTRICT ON DELETE CASCADE DEFERRABLE INITIALLY DEFERRED
);
CREATE INDEX device_media_volumes_owner ON device_media_volumes(device_id, volume_id);

INSERT INTO media_volumes(volume_id, content_sha256, target_machine_id)
SELECT volume_id, content_sha256, target_machine_id FROM legacy_bmc_media_volumes;
INSERT INTO bmc_media_volumes(volume_id, target_machine_id, bmc_machine_id)
SELECT volume_id, target_machine_id, bmc_machine_id FROM legacy_bmc_media_volumes;
DROP TABLE legacy_bmc_media_volumes;

-- New uploads insert their subtype first, then the common row in the SAME
-- transaction. The deferred composite FK forbids committing an orphan subtype;
-- this trigger forbids creating common media without exactly one subtype.
CREATE TRIGGER media_volume_requires_owner AFTER INSERT ON media_volumes
WHEN (SELECT count(*) FROM bmc_media_volumes WHERE volume_id = NEW.volume_id)
   + (SELECT count(*) FROM device_media_volumes WHERE volume_id = NEW.volume_id) <> 1
BEGIN
    SELECT RAISE(ABORT, 'media volume requires exactly one owner');
END;
CREATE TRIGGER bmc_media_owner_exclusive BEFORE INSERT ON bmc_media_volumes
WHEN EXISTS (SELECT 1 FROM device_media_volumes WHERE volume_id = NEW.volume_id)
BEGIN
    SELECT RAISE(ABORT, 'media volume already has a device owner');
END;
CREATE TRIGGER device_media_owner_exclusive BEFORE INSERT ON device_media_volumes
WHEN EXISTS (SELECT 1 FROM bmc_media_volumes WHERE volume_id = NEW.volume_id)
BEGIN
    SELECT RAISE(ABORT, 'media volume already has a BMC owner');
END;

-- Published ownership is immutable. Delete the volume to remove its common
-- media and subtype rows together. Direct deletion must not turn media into
-- writable data, or leave common media without its owner.
CREATE TRIGGER media_volume_immutable BEFORE UPDATE ON media_volumes
WHEN NEW.volume_id <> OLD.volume_id OR NEW.target_machine_id <> OLD.target_machine_id
  OR NEW.content_sha256 <> OLD.content_sha256
BEGIN
    SELECT RAISE(ABORT, 'media volume identity is immutable');
END;
CREATE TRIGGER bmc_media_owner_immutable BEFORE UPDATE ON bmc_media_volumes
WHEN NEW.volume_id <> OLD.volume_id OR NEW.target_machine_id <> OLD.target_machine_id
  OR NEW.bmc_machine_id <> OLD.bmc_machine_id
BEGIN
    SELECT RAISE(ABORT, 'BMC media ownership is immutable');
END;
CREATE TRIGGER device_media_owner_immutable BEFORE UPDATE ON device_media_volumes
WHEN NEW.volume_id <> OLD.volume_id OR NEW.target_machine_id <> OLD.target_machine_id
  OR NEW.device_id <> OLD.device_id OR NEW.device_port <> OLD.device_port
  OR NEW.device_binding_id <> OLD.device_binding_id OR NEW.device_epoch <> OLD.device_epoch
BEGIN
    SELECT RAISE(ABORT, 'device media ownership is immutable');
END;
CREATE TRIGGER media_volume_delete_with_volume BEFORE DELETE ON media_volumes
WHEN EXISTS (SELECT 1 FROM volumes WHERE id = OLD.volume_id)
BEGIN
    SELECT RAISE(ABORT, 'delete the volume before its media identity');
END;
CREATE TRIGGER bmc_media_owner_delete_with_media BEFORE DELETE ON bmc_media_volumes
WHEN EXISTS (SELECT 1 FROM media_volumes WHERE volume_id = OLD.volume_id)
BEGIN
    SELECT RAISE(ABORT, 'delete the media volume before its BMC owner');
END;
CREATE TRIGGER device_media_owner_delete_with_media BEFORE DELETE ON device_media_volumes
WHEN EXISTS (SELECT 1 FROM media_volumes WHERE volume_id = OLD.volume_id)
BEGIN
    SELECT RAISE(ABORT, 'delete the media volume before its device owner');
END;
