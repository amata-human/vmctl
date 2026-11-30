// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

use super::*;
use crate::test_support::{TestCallbacks, host_info};
use crate::{HardwareType, MachineRouterOptions, machine_router};
use axum::{
    Router,
    body::{Body, to_bytes},
    http::{Request, StatusCode},
};
use serde_json::{Value, json};
use std::fs;
use std::os::unix::fs::PermissionsExt;
use tower::ServiceExt;

async fn request(router: &Router, method: &str, path: &str, body: Value) -> (StatusCode, Value) {
    let response = router
        .clone()
        .oneshot(
            Request::builder()
                .method(method)
                .uri(path)
                .header("content-type", "application/json")
                .body(Body::from(body.to_string()))
                .unwrap(),
        )
        .await
        .unwrap();
    let status = response.status();
    let body = to_bytes(response.into_body(), usize::MAX).await.unwrap();
    (
        status,
        if body.is_empty() {
            Value::Null
        } else {
            serde_json::from_slice(&body).unwrap_or(Value::Null)
        },
    )
}

async fn fixture() -> (
    tempfile::TempDir,
    LibvirtBackend,
    Router,
    BmcState<LibvirtCallbacks>,
) {
    let dir = tempfile::tempdir().unwrap();
    let virsh = dir.path().join("virsh");
    fs::write(
        &virsh,
        r#"#!/bin/sh
set -eu
base=$(dirname "$0")
printf '%s\n' "$3" >> "$base/log"
case "$3" in
 domstate) printf 'running\n';;
 dumpxml) printf '<domain><os><boot dev="hd"/></os><devices/></domain>\n';;
 define) cp "$4" "$base/defined";;
 start|reset|reboot) [ ! -e "$base/fail" ]; cp "$base/defined" "$base/selected";;
 domblklist) printf 'Type Device Target Source\n';;
 destroy|shutdown) :;;
 *) exit 1;;
esac
"#,
    )
    .unwrap();
    fs::set_permissions(&virsh, fs::Permissions::from_mode(0o755)).unwrap();
    let config = Config {
        state_file: None,
        virsh_path: virsh,
        uri: "vm:///system".into(),
        domain: "target".into(),
        virtual_media_targets: BTreeMap::from([("ConfigCd".into(), "sdc".into())]),
    };
    let stop = CancellationToken::new();
    let (_, callbacks) = LibvirtActor::new(config.clone(), stop.drop_guard());
    let callbacks = Arc::new(callbacks);
    let (router, state) = machine_router(
        &host_info(HardwareType::DellPowerEdgeR750),
        callbacks.clone(),
        "host".into(),
        false,
        media_options(),
    );
    let mut backend = LibvirtBackend {
        config,
        persistence: None,
        persistence_retry: None,
        restore_boot_after_power_on: false,
        system_state: None,
        applied_state: AppliedState::default(),
        refresh_pending: callbacks.refresh_pending.clone(),
        power_state: callbacks.power_state.clone(),
    };
    backend.init(state.system_state.clone()).await.unwrap();
    (dir, backend, router, state)
}
const SYSTEM: &str = "/redfish/v1/Systems/System.Embedded.1";

#[tokio::test]
async fn persistent_order_before_consecutive_resets() {
    let (dir, mut backend, router, _state) = fixture().await;
    assert_eq!(
        request(
            &router,
            "PATCH",
            SYSTEM,
            json!({"Boot":{"BootOrder":["Boot0000","Boot0001"]}})
        )
        .await
        .0,
        StatusCode::OK
    );
    backend.refresh().await;
    for _ in 0..2 {
        fs::write(dir.path().join("log"), "").unwrap();
        backend
            .send_power_command(ResourceResetType::ForceRestart)
            .await
            .unwrap();
        let log = fs::read_to_string(dir.path().join("log")).unwrap();
        assert!(
            log.contains("define\nreset\n"),
            "boot order was not reapplied before reset: {log}"
        );
    }
}

#[tokio::test]
async fn once_override_consumed_after_reset() {
    let (dir, mut backend, router, state) = fixture().await;
    assert_eq!(request(&router, "PATCH", SYSTEM, json!({"Boot":{"BootOrder":["Boot0001","Boot0000"],"BootSourceOverrideEnabled":"Once","BootSourceOverrideTarget":"Pxe"}})).await.0, StatusCode::OK);
    backend.refresh().await;
    backend
        .send_power_command(ResourceResetType::ForceRestart)
        .await
        .unwrap();
    assert!(
        fs::read_to_string(dir.path().join("selected"))
            .unwrap()
            .contains("network")
    );
    assert_eq!(
        state
            .system_state
            .controlled_system()
            .unwrap()
            .boot_source_override()["BootSourceOverrideEnabled"],
        "Disabled"
    );
    backend
        .send_power_command(ResourceResetType::ForceRestart)
        .await
        .unwrap();
    assert!(
        !fs::read_to_string(dir.path().join("selected"))
            .unwrap()
            .contains("network")
    );
}

#[tokio::test]
async fn hpe_warm_reset_is_force_restart() {
    let dpu = {
        let mut pool = crate::test_support::TEST_MAC_POOL.lock().unwrap();
        crate::MachineInfo::Dpu(crate::DpuMachineInfo::new(
            HardwareType::HpeProliantDl380aGen11,
            &mut pool,
            crate::DpuSettings::default(),
        ))
    };
    for (info, expected) in [
        (
            host_info(HardwareType::HpeProliantDl380aGen11),
            ResourceResetType::ForceRestart,
        ),
        (
            host_info(HardwareType::DellPowerEdgeR750),
            ResourceResetType::GracefulRestart,
        ),
        (dpu, ResourceResetType::GracefulRestart),
    ] {
        let callbacks = Arc::new(TestCallbacks::new(MockPowerState::On));
        let (router, _state) = machine_router(
            &info,
            callbacks.clone(),
            "host".into(),
            false,
            media_options(),
        );
        let (_, systems) = request(&router, "GET", "/redfish/v1/Systems", Value::Null).await;
        let path = format!(
            "{}/Actions/ComputerSystem.Reset",
            systems["Members"][0]["@odata.id"].as_str().unwrap()
        );
        for (index, (action, expected)) in [
            ("GracefulRestart", expected),
            ("ForceRestart", ResourceResetType::ForceRestart),
            ("GracefulShutdown", ResourceResetType::GracefulShutdown),
            ("ForceOff", ResourceResetType::ForceOff),
        ]
        .into_iter()
        .enumerate()
        {
            assert_eq!(
                request(&router, "POST", &path, json!({"ResetType": action}))
                    .await
                    .0,
                StatusCode::OK
            );
            callbacks.wait_for_command_count(index + 1).await;
            assert_eq!(
                callbacks.commands.lock().unwrap()[index],
                expected,
                "{action}"
            );
        }
    }
}

#[tokio::test]
async fn explicit_media_boot_route_validates_missing_identity() {
    let (_dir, _backend, router, _state) = fixture().await;
    let (status, _) = request(
        &router,
        "POST",
        &format!("{SYSTEM}/VirtualMedia/ConfigCd/Actions/Oem/VM.BootOnce"),
        json!({"Image":"http://example.test/media"}),
    )
    .await;
    assert_eq!(
        status,
        StatusCode::BAD_REQUEST,
        "OEM route must exist and reject a missing MediaId"
    );
}

fn media_options() -> MachineRouterOptions {
    MachineRouterOptions {
        virtual_media_devices: Some(vec![crate::VirtualMediaDeviceConfig {
            id: "ConfigCd".into(),
            name: "Configuration Virtual CD".into(),
            media_types: vec!["CD".into()],
        }]),
        ..MachineRouterOptions::default()
    }
}

#[tokio::test]
async fn once_override_all_actions_and_failures() {
    let (dir, mut backend, router, state) = fixture().await;
    for action in [
        ResourceResetType::On,
        ResourceResetType::ForceOn,
        ResourceResetType::GracefulRestart,
        ResourceResetType::ForceRestart,
        ResourceResetType::PowerCycle,
        ResourceResetType::FullPowerCycle,
    ] {
        assert_eq!(request(&router,"PATCH",SYSTEM,json!({"Boot":{"BootOrder":["Boot0001","Boot0000"],"BootSourceOverrideEnabled":"Once","BootSourceOverrideTarget":"Pxe"}})).await.0,StatusCode::OK);
        backend.refresh().await;
        backend.send_power_command(action).await.unwrap();
        assert!(
            fs::read_to_string(dir.path().join("selected"))
                .unwrap()
                .contains("network"),
            "{action:?}"
        );
        assert_eq!(
            state
                .system_state
                .controlled_system()
                .unwrap()
                .boot_source_override()["BootSourceOverrideEnabled"],
            "Disabled",
            "{action:?}"
        );
        backend
            .send_power_command(ResourceResetType::ForceRestart)
            .await
            .unwrap();
        assert!(
            !fs::read_to_string(dir.path().join("selected"))
                .unwrap()
                .contains("network"),
            "{action:?}"
        );
    }
    assert_eq!(request(&router,"PATCH",SYSTEM,json!({"Boot":{"BootSourceOverrideEnabled":"Continuous","BootSourceOverrideTarget":"Pxe"}})).await.0,StatusCode::OK);
    backend.refresh().await;
    for _ in 0..2 {
        backend
            .send_power_command(ResourceResetType::ForceRestart)
            .await
            .unwrap();
        assert_eq!(
            state
                .system_state
                .controlled_system()
                .unwrap()
                .boot_source_override()["BootSourceOverrideEnabled"],
            "Continuous"
        );
    }
    assert_eq!(
        request(
            &router,
            "PATCH",
            SYSTEM,
            json!({"Boot":{"BootSourceOverrideEnabled":"Once"}})
        )
        .await
        .0,
        StatusCode::OK
    );
    backend.refresh().await;
    fs::write(dir.path().join("fail"), "").unwrap();
    assert!(
        backend
            .send_power_command(ResourceResetType::ForceRestart)
            .await
            .is_err()
    );
    assert_eq!(
        state
            .system_state
            .controlled_system()
            .unwrap()
            .boot_source_override()["BootSourceOverrideEnabled"],
        "Once"
    );
    backend
        .send_power_command(ResourceResetType::ForceOff)
        .await
        .unwrap();
    assert_eq!(
        state
            .system_state
            .controlled_system()
            .unwrap()
            .boot_source_override()["BootSourceOverrideEnabled"],
        "Once"
    );
}

#[tokio::test]
async fn native_libvirt_reset_keeps_upstream_semantics() {
    let (dir, mut backend, router, state) = fixture().await;
    backend.config.uri = "test:///default".into();
    assert_eq!(
        request(
            &router,
            "PATCH",
            SYSTEM,
            json!({"Boot":{"BootSourceOverrideEnabled":"Once","BootSourceOverrideTarget":"Pxe"}})
        )
        .await
        .0,
        StatusCode::OK
    );
    backend.refresh().await;
    fs::write(dir.path().join("log"), "").unwrap();
    backend
        .send_power_command(ResourceResetType::ForceRestart)
        .await
        .unwrap();
    assert_eq!(
        fs::read_to_string(dir.path().join("log")).unwrap(),
        "reset\n"
    );
    assert_eq!(
        state
            .system_state
            .controlled_system()
            .unwrap()
            .boot_source_override()["BootSourceOverrideEnabled"],
        "Once"
    );
}

fn media_virsh(dir: &std::path::Path) {
    fs::write(dir.join("virsh"), r#"#!/bin/sh
set -eu
base=$(dirname "$0")
printf '%s\n' "$3" >> "$base/log"
case "$3" in
 domstate) if [ -e "$base/off" ]; then printf 'shut off\n'; else printf 'running\n'; fi;;
 dumpxml) printf '<domain><os><boot dev="hd"/></os><devices/></domain>\n';;
 define) :;;
 attach-device) [ ! -e "$base/attach-fails" ]; printf 'media-1\n' > "$base/identity";;
 domblklist) printf 'Type Device Target Source\nfile cdrom sdc vm-media://%s\n' "$(cat "$base/identity")";;
 boot-selection) cat "$base/selection";;
 boot-default) [ ! -e "$base/cancel-fails" ]; printf '{"pending":{"boot_device":"disk"}}' > "$base/selection";;
 boot-once-media) [ "$5" = media-1 ];;
 reset|start) [ ! -e "$base/boot-fails" ];;
 *) exit 1;;
esac
"#).unwrap();
    fs::write(dir.join("selection"), "{}").unwrap();
}

#[tokio::test]
async fn media_identity_retry_and_failure_matrix() {
    let (dir, mut backend, router, _state) = fixture().await;
    media_virsh(dir.path());
    backend
        .config
        .virtual_media_targets
        .insert("ConfigCd".into(), "sdc".into());
    let image = "http://example.test/request.img";
    assert_eq!(
        request(
            &router,
            "POST",
            &format!("{SYSTEM}/VirtualMedia/ConfigCd/Actions/VirtualMedia.InsertMedia"),
            json!({"Image":image})
        )
        .await
        .0,
        StatusCode::NO_CONTENT
    );
    assert_eq!(
        backend
            .inserted_media_id("ConfigCd", image)
            .await
            .unwrap()
            .as_deref(),
        Some("media-1")
    );
    for (name, selection, success, boots) in [
        ("initial", json!({}), true, true),
        (
            "network",
            json!({"pending":{"boot_device":"network"}}),
            true,
            true,
        ),
        (
            "same media",
            json!({"pending":{"boot_device":"media","media_id":"media-1"}}),
            true,
            true,
        ),
        (
            "other media",
            json!({"pending":{"boot_device":"media","media_id":"other"}}),
            false,
            false,
        ),
        (
            "reserved",
            json!({"reserved":{"media_id":"media-1"}}),
            true,
            false,
        ),
        (
            "started",
            json!({"attempt":{"media_id":"media-1","state":"started"}}),
            true,
            false,
        ),
        (
            "uncertain",
            json!({"attempt":{"media_id":"media-1","state":"uncertain"}}),
            false,
            false,
        ),
    ] {
        fs::write(dir.path().join("selection"), selection.to_string()).unwrap();
        fs::write(dir.path().join("log"), "").unwrap();
        assert_eq!(
            backend
                .boot_virtual_media_once("ConfigCd", image, "media-1")
                .await
                .is_ok(),
            success,
            "{name}"
        );
        let log = fs::read_to_string(dir.path().join("log")).unwrap();
        assert_eq!(log.contains("reset\n"), boots, "{name}");
        assert_eq!(log.contains("boot-once-media\n"), boots, "{name}");
        assert!(!log.contains("define\n"), "{name}");
        assert!(
            !log.contains("attach-device\n"),
            "identical media replaced: {name}"
        );
    }
    fs::write(
        dir.path().join("selection"),
        r#"{"pending":{"boot_device":"network"}}"#,
    )
    .unwrap();
    fs::write(dir.path().join("cancel-fails"), "").unwrap();
    fs::write(dir.path().join("log"), "").unwrap();
    assert!(
        backend
            .boot_virtual_media_once("ConfigCd", image, "media-1")
            .await
            .is_err()
    );
    assert!(
        !fs::read_to_string(dir.path().join("log"))
            .unwrap()
            .contains("boot-once-media")
    );
    fs::remove_file(dir.path().join("cancel-fails")).unwrap();
    fs::write(dir.path().join("selection"), "{}").unwrap();
    fs::write(dir.path().join("boot-fails"), "").unwrap();
    assert!(
        backend
            .boot_virtual_media_once("ConfigCd", image, "media-1")
            .await
            .is_err()
    );
    fs::remove_file(dir.path().join("boot-fails")).unwrap();
    fs::write(dir.path().join("identity"), "replaced").unwrap();
    assert!(
        backend
            .boot_virtual_media_once("ConfigCd", image, "media-1")
            .await
            .is_err()
    );
    assert!(
        backend
            .boot_virtual_media_once("ConfigCd", "http://example.test/other", "replaced")
            .await
            .is_err()
    );
    fs::write(dir.path().join("identity"), "media-1").unwrap();
    fs::write(dir.path().join("off"), "").unwrap();
    fs::write(dir.path().join("log"), "").unwrap();
    backend
        .boot_virtual_media_once("ConfigCd", image, "media-1")
        .await
        .unwrap();
    assert!(
        fs::read_to_string(dir.path().join("log"))
            .unwrap()
            .contains("start\n")
    );
}

#[tokio::test]
async fn media_route_awaits_actor_and_binds_identity() {
    let (dir, backend, _router, _state) = fixture().await;
    media_virsh(dir.path());
    let mut config = backend.config.clone();
    config
        .virtual_media_targets
        .insert("ConfigCd".into(), "sdc".into());
    let stop = CancellationToken::new();
    let (actor, callbacks) = LibvirtActor::new(config, stop.clone().drop_guard());
    let callbacks = Arc::new(callbacks);
    let (router, state) = machine_router(
        &host_info(HardwareType::DellPowerEdgeR750),
        callbacks.clone(),
        "host".into(),
        false,
        media_options(),
    );
    let mut tasks = JoinSet::new();
    actor.run(&state, &mut tasks, stop).await.unwrap();
    let path = format!("{SYSTEM}/VirtualMedia/ConfigCd");
    let image = "http://example.test/request.img";
    assert_eq!(
        request(
            &router,
            "POST",
            &format!("{path}/Actions/VirtualMedia.InsertMedia"),
            json!({"Image":image})
        )
        .await
        .0,
        StatusCode::NO_CONTENT
    );
    let (status, body) = request(&router, "GET", &path, Value::Null).await;
    assert_eq!(status, StatusCode::OK);
    assert_eq!(body["Oem"]["VM"]["MediaId"], "media-1");
    for (image, id, status) in [
        (image, "media-1", StatusCode::OK),
        (image, "replaced", StatusCode::BAD_REQUEST),
        (
            "http://example.test/other",
            "media-1",
            StatusCode::BAD_REQUEST,
        ),
    ] {
        assert_eq!(
            request(
                &router,
                "POST",
                &format!("{path}/Actions/Oem/VM.BootOnce"),
                json!({"Image":image,"MediaId":id})
            )
            .await
            .0,
            status
        );
    }
    fs::write(dir.path().join("boot-fails"), "").unwrap();
    assert_eq!(
        request(
            &router,
            "POST",
            &format!("{path}/Actions/Oem/VM.BootOnce"),
            json!({"Image":image,"MediaId":"media-1"})
        )
        .await
        .0,
        StatusCode::INTERNAL_SERVER_ERROR
    );
    callbacks.finish().await.unwrap();
    tasks.join_all().await;
}

#[tokio::test]
async fn upstream_loads_legacy_account_snapshot() {
    let (dir, backend, _router, _state) = fixture().await;
    let path = dir.path().join("accounts.json");
    // Literal version-1 document written by the retired persistent-accounts patch.
    let legacy = json!({"version":1,"accounts":[{"id":"2","username":"previously-renamed","password":"test-only-rotated","factory_default_password":"factory_password","role_id":"Administrator"}]});
    fs::write(&path, legacy.to_string()).unwrap();
    let mut config = backend.config.clone();
    config.state_file = Some(path.clone());
    let stop = CancellationToken::new();
    let (actor, callbacks) = LibvirtActor::new(config, stop.clone().drop_guard());
    let callbacks = Arc::new(callbacks);
    let (_router, state) = machine_router(
        &host_info(HardwareType::GenericAmi),
        callbacks.clone(),
        "host".into(),
        false,
        MachineRouterOptions::default(),
    );
    let mut tasks = JoinSet::new();
    actor.run(&state, &mut tasks, stop).await.unwrap();
    assert_eq!(serde_json::to_value(state.persisted()).unwrap(), legacy);
    callbacks.finish().await.unwrap();
    tasks.join_all().await;
    assert_eq!(
        serde_json::from_slice::<Value>(&fs::read(&path).unwrap()).unwrap(),
        legacy
    );
}
