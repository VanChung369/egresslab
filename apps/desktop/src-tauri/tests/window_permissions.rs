use serde_json::Value;
use std::{
    fs,
    path::{Path, PathBuf},
    slice,
};
use tauri::{
    plugin::Plugin,
    utils::{
        acl::capability::{Capability, CapabilityFile},
        config::Config,
    },
};

const BASE_CONFIG: &str = "tauri.conf.json";
const COMMAND_ATTRIBUTE: &str = "#[tauri::command]";
const WINDOW_GUARD: &str =
    "if window.label() != MAIN_WINDOW { return Err(WINDOW_NOT_AUTHORIZED.into()); }";

fn crate_path(relative: &str) -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR")).join(relative)
}

fn files_under(dir: &Path) -> Vec<PathBuf> {
    let mut files = Vec::new();
    for entry in fs::read_dir(dir).unwrap() {
        let path = entry.unwrap().path();
        if path.is_dir() {
            files.extend(files_under(&path));
        } else {
            files.push(path);
        }
    }
    files
}

fn capabilities() -> Vec<Capability> {
    let mut capabilities = Vec::new();
    for path in files_under(&crate_path("capabilities")) {
        match CapabilityFile::load(&path).unwrap_or_else(|e| panic!("{}: {e}", path.display())) {
            CapabilityFile::Capability(capability) => capabilities.push(capability),
            CapabilityFile::List(list) | CapabilityFile::NamedList { capabilities: list } => {
                capabilities.extend(list)
            }
        }
    }
    assert!(!capabilities.is_empty(), "no capability files");
    capabilities
}

fn config_files() -> Vec<(String, Value)> {
    fs::read_dir(crate_path(""))
        .unwrap()
        .filter_map(|entry| {
            let path = entry.unwrap().path();
            let name = path.file_name()?.to_str()?.to_string();
            (name.starts_with("tauri.") && name.ends_with(".json")).then(|| {
                let json = serde_json::from_str(&fs::read_to_string(&path).unwrap()).unwrap();
                (name, json)
            })
        })
        .collect()
}

fn main_window_label() -> String {
    let base = fs::read_to_string(crate_path(BASE_CONFIG)).unwrap();
    let config: Config = serde_json::from_str(&base).unwrap();
    assert_eq!(config.app.windows.len(), 1, "the app has one window");
    config.app.windows[0].label.clone()
}

fn squeezed(text: &str) -> String {
    text.split_whitespace().collect::<Vec<_>>().join(" ")
}

#[test]
fn capabilities_target_only_the_main_window() {
    let main = main_window_label();
    for capability in capabilities() {
        assert_eq!(
            capability.windows,
            slice::from_ref(&main),
            "{}",
            capability.identifier
        );
        assert!(capability.webviews.is_empty(), "{}", capability.identifier);
        assert!(capability.remote.is_none(), "{}", capability.identifier);
    }
}

#[test]
fn the_webview_has_no_shell_permission() {
    let shell = tauri_plugin_shell::init::<tauri::Wry>();
    for capability in capabilities() {
        for permission in &capability.permissions {
            assert_ne!(
                permission.identifier().get_prefix(),
                Some(shell.name()),
                "{} grants {}",
                capability.identifier,
                permission.identifier().get()
            );
        }
    }
}

#[test]
fn no_config_adds_a_window_or_an_inline_capability() {
    let configs = config_files();
    assert!(configs.iter().any(|(name, _)| name == BASE_CONFIG));
    for (name, config) in configs {
        assert!(
            config.pointer("/app/security/capabilities").is_none(),
            "{name} declares capabilities"
        );
        if name != BASE_CONFIG {
            assert!(
                config.pointer("/app/windows").is_none(),
                "{name} declares windows"
            );
        }
    }
}

#[test]
fn every_command_refuses_other_windows() {
    let mut guarded = Vec::new();
    for path in files_under(&crate_path("src")) {
        let source = fs::read_to_string(&path).unwrap();
        for item in source.split(COMMAND_ATTRIBUTE).skip(1) {
            let command = &item[..item.find("\n}\n").unwrap_or(item.len())];
            let name = command
                .split("fn ")
                .nth(1)
                .and_then(|rest| rest.split(['(', '<']).next())
                .unwrap_or_default()
                .to_string();
            let command = squeezed(command);
            assert!(
                command.contains("window: WebviewWindow"),
                "{name} takes no window"
            );
            assert!(command.contains(WINDOW_GUARD), "{name} answers any window");
            guarded.push(name);
        }
    }

    let lib = fs::read_to_string(crate_path("src/lib.rs")).unwrap();
    let handler = lib
        .split("generate_handler![")
        .nth(1)
        .and_then(|rest| rest.split(']').next())
        .unwrap();
    let mut registered: Vec<String> = handler
        .split(',')
        .map(str::trim)
        .filter(|entry| !entry.is_empty())
        .map(|entry| entry.rsplit("::").next().unwrap().to_string())
        .collect();

    assert!(!registered.is_empty(), "no commands registered");
    guarded.sort();
    registered.sort();
    assert_eq!(guarded, registered);
}
