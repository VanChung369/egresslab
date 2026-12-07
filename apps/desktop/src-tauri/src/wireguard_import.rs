use crate::controller::{ControllerSupervisor, DesktopRequest, MAIN_WINDOW, WINDOW_NOT_AUTHORIZED};
use base64::{engine::general_purpose::STANDARD, Engine};
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};
use std::{
    collections::HashMap,
    fs::{self, File},
    io::Read,
    net::IpAddr,
    path::Path,
    sync::{Arc, Mutex},
};
use tauri::{AppHandle, State, WebviewWindow};
use tauri_plugin_dialog::DialogExt;
use zeroize::Zeroizing;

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
const CONFIG_CLIPBOARD_UNAVAILABLE: &str = "CONFIG_CLIPBOARD_UNAVAILABLE";
const CONFIG_NOT_LOADED: &str = "CONFIG_NOT_LOADED";

#[derive(Default)]
pub struct PendingConfig(Mutex<HashMap<String, Zeroizing<Vec<u8>>>>);

fn slot_key(stage_role: Option<&str>) -> Result<&'static str, String> {
    match stage_role {
        None => Ok("single"),
        Some("entry") => Ok("entry"),
        Some("exit") => Ok("exit"),
        Some(_) => Err("Invalid import request".into()),
    }
}

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ConfigSource {
    Clipboard,
    File,
}

#[derive(Default, Serialize)]
pub struct ConfigPreview {
    private_key_format_valid: bool,
    endpoint: Option<String>,
    address: Option<String>,
    peer_public_key: Option<String>,
    allowed_ips: Option<String>,
    keepalive: Option<u16>,
}

fn safe_prefixes(value: &str) -> Option<String> {
    let prefixes: Vec<_> = value.split(',').map(str::trim).collect();
    if !prefixes.is_empty()
        && prefixes.len() <= 32
        && prefixes.iter().all(|prefix| {
            let Some((address, bits)) = prefix.split_once('/') else {
                return false;
            };
            match (address.parse::<IpAddr>(), bits.parse::<u8>()) {
                (Ok(IpAddr::V4(_)), Ok(bits)) => bits <= 32,
                (Ok(IpAddr::V6(_)), Ok(bits)) => bits <= 128,
                _ => false,
            }
        })
    {
        Some(prefixes.join(", "))
    } else {
        None
    }
}

// Preview metadata is allowlisted. The helper validates the full file during staging.
fn preview(config: &[u8]) -> ConfigPreview {
    let mut result = ConfigPreview::default();
    let Ok(text) = std::str::from_utf8(config) else {
        return result;
    };
    let mut section = "";
    let mut private_key_seen = false;
    for line in text.lines() {
        let line = line.split('#').next().unwrap_or("").trim();
        if line.starts_with('[') {
            section = line;
            continue;
        }
        let Some((key, value)) = line.split_once('=') else {
            continue;
        };
        let value = value.trim();
        match (section, key.trim()) {
            ("[Interface]", "PrivateKey") => {
                let mut decoded = Zeroizing::new([0u8; 33]);
                result.private_key_format_valid = !private_key_seen
                    && value.len() == 44
                    && STANDARD.decode_slice(value, &mut decoded[..]) == Ok(32);
                private_key_seen = true;
            }
            ("[Interface]", "Address") => {
                if let Some(prefixes) = safe_prefixes(value) {
                    if let Some(existing) = &mut result.address {
                        existing.push_str(", ");
                        existing.push_str(&prefixes);
                    } else {
                        result.address = Some(prefixes);
                    }
                }
            }
            ("[Peer]", "Endpoint") => {
                if let Some((host, port)) = value.rsplit_once(':') {
                    if !host.is_empty()
                        && host.len() <= 253
                        && port.parse::<u16>().is_ok_and(|p| p > 0)
                        && host
                            .bytes()
                            .all(|b| b.is_ascii_alphanumeric() || b".-:[]".contains(&b))
                    {
                        result.endpoint = Some(value.to_owned());
                    }
                }
            }
            ("[Peer]", "PublicKey") => {
                if value.len() == 44 && STANDARD.decode(value).is_ok_and(|key| key.len() == 32) {
                    result.peer_public_key = Some(format!("{}…{}", &value[..8], &value[40..]));
                }
            }
            ("[Peer]", "AllowedIPs") => result.allowed_ips = safe_prefixes(value),
            ("[Peer]", "PersistentKeepalive") => result.keepalive = value.parse().ok(),
            _ => {}
        }
    }
    result
}

fn pick_config(
    app: &AppHandle,
    window: &WebviewWindow,
) -> Result<Option<Zeroizing<Vec<u8>>>, String> {
    let Some(picked) = app
        .dialog()
        .file()
        .set_parent(window)
        .add_filter(PICKER_FILTER, PICKER_EXTENSIONS)
        .blocking_pick_file()
    else {
        return Ok(None);
    };
    let path = picked
        .into_path()
        .map_err(|_| CONFIG_UNREADABLE.to_string())?;
    read_config(&path).map(|config| Some(Zeroizing::new(config)))
}

#[tauri::command]
pub async fn prepare_wireguard_config(
    app: AppHandle,
    window: WebviewWindow,
    pending: State<'_, Arc<PendingConfig>>,
    source: ConfigSource,
    stage_role: Option<String>,
) -> Result<Option<ConfigPreview>, String> {
    if window.label() != MAIN_WINDOW {
        return Err(WINDOW_NOT_AUTHORIZED.into());
    }
    let slot = slot_key(stage_role.as_deref())?;
    let pending = Arc::clone(pending.inner());
    tauri::async_runtime::spawn_blocking(move || {
        let config = match source {
            ConfigSource::File => match pick_config(&app, &window)? {
                Some(config) => config,
                None => return Ok(None),
            },
            ConfigSource::Clipboard => {
                let text = arboard::Clipboard::new()
                    .and_then(|mut clipboard| clipboard.get_text())
                    .map_err(|_| CONFIG_CLIPBOARD_UNAVAILABLE.to_string())?;
                let config = Zeroizing::new(text.into_bytes());
                if config.is_empty() {
                    return Err(CONFIG_EMPTY.into());
                }
                if config.len() > MAX_CONFIG {
                    return Err(CONFIG_TOO_LARGE.into());
                }
                config
            }
        };
        let summary = preview(&config);
        pending
            .0
            .lock()
            .map_err(|_| CONFIG_UNREADABLE.to_string())?
            .insert(slot.to_owned(), config);
        Ok(Some(summary))
    })
    .await
    .map_err(|_| "Import task failed".to_string())?
}

#[tauri::command]
pub fn discard_wireguard_config(
    window: WebviewWindow,
    pending: State<'_, Arc<PendingConfig>>,
    stage_role: Option<String>,
) -> Result<(), String> {
    if window.label() != MAIN_WINDOW {
        return Err(WINDOW_NOT_AUTHORIZED.into());
    }
    let mut map = pending
        .0
        .lock()
        .map_err(|_| CONFIG_UNREADABLE.to_string())?;
    if let Some(role) = stage_role.as_deref() {
        let slot = slot_key(Some(role))?;
        map.remove(slot);
    } else {
        map.clear();
    }
    Ok(())
}

#[tauri::command]
pub async fn stage_wireguard_config(
    app: AppHandle,
    window: WebviewWindow,
    pending: State<'_, Arc<PendingConfig>>,
    supervisor: State<'_, Arc<ControllerSupervisor>>,
    profile_id: String,
    runtime_id: String,
    stage_role: Option<String>,
) -> Result<Value, String> {
    if window.label() != MAIN_WINDOW {
        return Err(WINDOW_NOT_AUTHORIZED.into());
    }
    let slot = slot_key(stage_role.as_deref())?;
    if !valid_id(&profile_id, PROFILE_ID_PREFIX, PROFILE_ID_HEX)
        || !valid_id(&runtime_id, RUNTIME_ID_PREFIX, RUNTIME_ID_HEX)
    {
        return Err("Invalid import request".into());
    }
    let supervisor = Arc::clone(supervisor.inner());
    let request = {
        let pending = pending
            .0
            .lock()
            .map_err(|_| CONFIG_UNREADABLE.to_string())?;
        let config = pending.get(slot).ok_or(CONFIG_NOT_LOADED)?;
        import_request(&profile_id, &runtime_id, stage_role.as_deref(), config)
    };
    tauri::async_runtime::spawn_blocking(move || supervisor.request(&app, request))
        .await
        .map_err(|_| "Import task failed".to_string())?
}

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
    });
    body["config"] = Value::String(STANDARD.encode(config));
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
        let Some(config) = pick_config(&app, &window)? else {
            return Ok(None);
        };
        let request = import_request(&profile_id, &runtime_id, stage_role.as_deref(), &config);
        drop(config);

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

    #[test]
    fn preview_exposes_only_safe_fields() {
        let key = STANDARD.encode([42u8; 32]);
        let config = format!(
            concat!(
                "[Interface]\nPrivateKey = do-not-return-this\nAddress = 10.0.0.2/32\n",
                "[Peer]\nPublicKey = {}\nEndpoint = 198.51.100.7:51820\n",
                "AllowedIPs = 0.0.0.0/0\nPersistentKeepalive = 25\nCustom = do-not-return-this"
            ),
            key
        );
        let result = preview(config.as_bytes());
        assert!(!result.private_key_format_valid);
        assert_eq!(result.address.as_deref(), Some("10.0.0.2/32"));
        assert_eq!(result.endpoint.as_deref(), Some("198.51.100.7:51820"));
        assert_eq!(result.allowed_ips.as_deref(), Some("0.0.0.0/0"));
        assert_eq!(result.keepalive, Some(25));
        let serialized = serde_json::to_string(&result).unwrap();
        assert!(!serialized.contains("do-not-return-this"));
        assert!(!serialized.contains(&key));
        let config = format!("[Interface]\nPrivateKey = {key}\n");
        let result = preview(config.as_bytes());
        assert!(result.private_key_format_valid);
        assert!(!serde_json::to_string(&result).unwrap().contains(&key));
        assert!(!preview(config.repeat(2).as_bytes()).private_key_format_valid);
        assert!(
            preview(b"[Interface]\nAddress = not-an-address\n[Peer]\nEndpoint = bad host:25")
                .endpoint
                .is_none()
        );
    }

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

    #[test]
    fn maps_stage_role_to_pending_slot() {
        assert_eq!(slot_key(None).unwrap(), "single");
        assert_eq!(slot_key(Some("entry")).unwrap(), "entry");
        assert_eq!(slot_key(Some("exit")).unwrap(), "exit");
        assert!(slot_key(Some("other")).is_err());

        let pending = PendingConfig::default();
        {
            let mut map = pending.0.lock().unwrap();
            map.insert(
                slot_key(Some("entry")).unwrap().to_owned(),
                Zeroizing::new(b"entry-conf".to_vec()),
            );
            map.insert(
                slot_key(Some("exit")).unwrap().to_owned(),
                Zeroizing::new(b"exit-conf".to_vec()),
            );
            assert_eq!(map.get("entry").unwrap().as_slice(), b"entry-conf");
            assert_eq!(map.get("exit").unwrap().as_slice(), b"exit-conf");
            map.remove("entry");
            assert!(!map.contains_key("entry"));
            assert!(map.contains_key("exit"));
            map.clear();
            assert!(map.is_empty());
        }
    }
}
