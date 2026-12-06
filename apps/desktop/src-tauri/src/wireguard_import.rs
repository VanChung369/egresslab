use crate::controller::{ControllerSupervisor, DesktopRequest, MAIN_WINDOW, WINDOW_NOT_AUTHORIZED};
use base64::{engine::general_purpose::STANDARD, Engine};
use serde_json::{json, Value};
use std::{
    fs::{self, File},
    io::Read,
    path::Path,
    sync::Arc,
};
use tauri::{AppHandle, State, WebviewWindow};
use tauri_plugin_dialog::DialogExt;

// The helper's bound on one staged config.
const MAX_CONFIG: usize = 16 * 1024;

const IMPORT_METHOD: &str = "POST";
const IMPORT_PATH: &str = "/operations";
const IMPORT_KIND: &str = "import_wireguard";

const PROFILE_ID_PREFIX: &str = "profile_";
const PROFILE_ID_HEX: usize = 16;
const RUNTIME_ID_PREFIX: &str = "runtime_";
const RUNTIME_ID_HEX: usize = 32;

const PICKER_FILTER: &str = "WireGuard";
const PICKER_EXTENSIONS: &[&str] = &["conf"];

// Codes the webview shows for a file the app would not send.
const CONFIG_EMPTY: &str = "CONFIG_EMPTY";
const CONFIG_TOO_LARGE: &str = "CONFIG_TOO_LARGE";
const CONFIG_UNREADABLE: &str = "CONFIG_UNREADABLE";

fn valid_id(id: &str, prefix: &str, hex_len: usize) -> bool {
    id.strip_prefix(prefix).is_some_and(|rest| {
        rest.len() == hex_len
            && rest
                .bytes()
                .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
    })
}

fn read_config(path: &Path) -> Result<Vec<u8>, String> {
    // Before the open, which would wait forever on a FIFO with no writer.
    if !fs::metadata(path).map_err(|_| CONFIG_UNREADABLE)?.is_file() {
        return Err(CONFIG_UNREADABLE.into());
    }

    let file = File::open(path).map_err(|_| CONFIG_UNREADABLE)?;

    if !file.metadata().map_err(|_| CONFIG_UNREADABLE)?.is_file() {
        return Err(CONFIG_UNREADABLE.into());
    }

    let mut config = Vec::with_capacity(MAX_CONFIG + 1);

    if file
        .take(MAX_CONFIG as u64 + 1)
        .read_to_end(&mut config)
        .is_err()
    {
        config.fill(0);
        return Err(CONFIG_UNREADABLE.into());
    }

    if config.len() > MAX_CONFIG {
        config.fill(0);
        return Err(CONFIG_TOO_LARGE.into());
    }

    if config.is_empty() {
        return Err(CONFIG_EMPTY.into());
    }

    Ok(config)
}

fn import_request(
    profile_id: &str,
    runtime_id: &str,
    stage_role: Option<&str>,
    config: &[u8],
) -> DesktopRequest {
    let mut body = json!({
        "kind": IMPORT_KIND,
        "profile_id": profile_id,
        "runtime_id": runtime_id,
        "config": STANDARD.encode(config),
    });
    if let Some(role) = stage_role {
        body["stage_role"] = json!(role);
    }
    DesktopRequest::new(IMPORT_METHOD, IMPORT_PATH, body)
}

// The app picks and reads the file and sends it to the controller itself, so the config never
// reaches the webview. None: the picker was cancelled.
#[tauri::command]
pub async fn import_wireguard_config(
    app: AppHandle,
    window: WebviewWindow,
    supervisor: State<'_, Arc<ControllerSupervisor>>,
    profile_id: String,
    runtime_id: String,
    stage_role: Option<String>,
) -> Result<Option<Value>, String> {
    if window.label() != MAIN_WINDOW {
        return Err(WINDOW_NOT_AUTHORIZED.into());
    }

    if !valid_id(&profile_id, PROFILE_ID_PREFIX, PROFILE_ID_HEX)
        || !valid_id(&runtime_id, RUNTIME_ID_PREFIX, RUNTIME_ID_HEX)
        || !matches!(stage_role.as_deref(), None | Some("entry" | "exit"))
    {
        return Err("Invalid import request".into());
    }

    let supervisor = Arc::clone(supervisor.inner());

    tauri::async_runtime::spawn_blocking(move || {
        let Some(picked) = app
            .dialog()
            .file()
            .set_parent(&window)
            .add_filter(PICKER_FILTER, PICKER_EXTENSIONS)
            .blocking_pick_file()
        else {
            return Ok(None);
        };

        let path = picked
            .into_path()
            .map_err(|_| CONFIG_UNREADABLE.to_string())?;

        let mut config = read_config(&path)?;
        let request = import_request(&profile_id, &runtime_id, stage_role.as_deref(), &config);
        config.fill(0);

        supervisor.request(&app, request).map(Some)
    })
    .await
    .map_err(|_| "Import task failed".to_string())?
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::{
        path::PathBuf,
        time::{SystemTime, UNIX_EPOCH},
    };

    struct Scratch(PathBuf);

    impl Scratch {
        fn new() -> Self {
            let nanos = SystemTime::now()
                .duration_since(UNIX_EPOCH)
                .unwrap()
                .as_nanos();
            let dir = std::env::temp_dir()
                .join(format!("egresslab-import-{}-{nanos}", std::process::id()));
            fs::create_dir_all(&dir).unwrap();
            Self(dir)
        }

        fn file(&self, name: &str, data: &[u8]) -> PathBuf {
            let path = self.0.join(name);
            fs::write(&path, data).unwrap();
            path
        }
    }

    impl Drop for Scratch {
        fn drop(&mut self) {
            let _ = fs::remove_dir_all(&self.0);
        }
    }

    #[test]
    fn reads_only_a_bounded_regular_file() {
        let scratch = Scratch::new();
        let config = b"[Interface]\nPrivateKey = test\n";

        assert_eq!(
            read_config(&scratch.file("ok.conf", config)).unwrap(),
            config
        );
        assert_eq!(
            read_config(&scratch.file("full.conf", &vec![b'a'; MAX_CONFIG]))
                .unwrap()
                .len(),
            MAX_CONFIG
        );
        assert_eq!(
            read_config(&scratch.file("large.conf", &vec![b'a'; MAX_CONFIG + 1])).unwrap_err(),
            CONFIG_TOO_LARGE
        );
        assert_eq!(
            read_config(&scratch.file("empty.conf", b"")).unwrap_err(),
            CONFIG_EMPTY
        );
        assert_eq!(read_config(&scratch.0).unwrap_err(), CONFIG_UNREADABLE);
        #[cfg(unix)]
        {
            let fifo = scratch.0.join("fifo.conf");
            assert!(std::process::Command::new("mkfifo")
                .arg(&fifo)
                .status()
                .unwrap()
                .success());
            assert_eq!(read_config(&fifo).unwrap_err(), CONFIG_UNREADABLE);
        }
        assert_eq!(
            read_config(&scratch.0.join("missing.conf")).unwrap_err(),
            CONFIG_UNREADABLE
        );
    }

    #[test]
    fn sends_the_config_base64_encoded() {
        let request = import_request(
            "profile_0123456789abcdef",
            "runtime_0123456789abcdef0123456789abcdef",
            Some("exit"),
            b"[Interface]\n",
        );

        let encoded = serde_json::to_string(&request.into_body()).unwrap();
        assert!(encoded.contains(r#""config":"W0ludGVyZmFjZV0K""#));
        assert!(encoded.contains(r#""kind":"import_wireguard""#));
        assert!(encoded.contains(r#""stage_role":"exit""#));
    }

    #[test]
    fn checks_the_ids() {
        assert!(valid_id(
            "profile_0123456789abcdef",
            PROFILE_ID_PREFIX,
            PROFILE_ID_HEX
        ));
        assert!(!valid_id(
            "profile_0123456789ABCDEF",
            PROFILE_ID_PREFIX,
            PROFILE_ID_HEX
        ));
        assert!(!valid_id("profile_0123", PROFILE_ID_PREFIX, PROFILE_ID_HEX));
        assert!(!valid_id(
            "runtime_0123456789abcdef0123456789abcdef/..",
            RUNTIME_ID_PREFIX,
            RUNTIME_ID_HEX
        ));
    }
}
