use crate::controller::{ControllerSupervisor, DesktopRequest, MAIN_WINDOW, WINDOW_NOT_AUTHORIZED};
use base64::{engine::general_purpose::STANDARD, Engine};
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};
use std::{
    collections::HashMap,
    fs::{File, OpenOptions},
    io::Read,
    net::IpAddr,
    path::Path,
    sync::{Arc, Mutex, PoisonError},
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
const CONFIG_INVALID: &str = "CONFIG_INVALID";

// The helper's sections, in their only order, and its options: only Address and DNS may repeat.
const INTERFACE_SECTION: &str = "[Interface]";
const PEER_SECTION: &str = "[Peer]";
const CONFIG_OPTIONS: &[(&str, &str)] = &[
    (INTERFACE_SECTION, "PrivateKey"),
    (INTERFACE_SECTION, "Address"),
    (INTERFACE_SECTION, "DNS"),
    (INTERFACE_SECTION, "MTU"),
    (PEER_SECTION, "PublicKey"),
    (PEER_SECTION, "PresharedKey"),
    (PEER_SECTION, "Endpoint"),
    (PEER_SECTION, "AllowedIPs"),
    (PEER_SECTION, "PersistentKeepalive"),
];
const REPEATABLE_OPTIONS: &[&str] = &["Address", "DNS"];

#[derive(Default)]
pub struct PendingConfig(Mutex<PendingSlots>);

#[derive(Default)]
struct PendingSlots {
    page: u64,
    slots: HashMap<String, Zeroizing<Vec<u8>>>,
}

impl PendingConfig {
    pub fn clear(&self) {
        let mut pending = self.0.lock().unwrap_or_else(PoisonError::into_inner);
        pending.page += 1;
        pending.slots.clear();
    }

    fn page(&self) -> Result<u64, String> {
        self.0
            .lock()
            .map(|pending| pending.page)
            .map_err(|_| CONFIG_UNREADABLE.to_string())
    }

    // False, and nothing kept, once the page that asked has been replaced.
    fn insert(&self, page: u64, slot: &str, config: Zeroizing<Vec<u8>>) -> Result<bool, String> {
        let mut pending = self.0.lock().map_err(|_| CONFIG_UNREADABLE.to_string())?;
        if pending.page != page {
            return Ok(false);
        }
        pending.slots.insert(slot.to_owned(), config);
        Ok(true)
    }
}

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

// Preview metadata is allowlisted. Lines the helper's parser refuses are refused here too; it
// validates the values during staging. Like the helper, each line is read as bytes up to its
// comment: anything not UTF-8 before a '#' fails every rule the helper has for it.
fn preview(config: &[u8]) -> Result<ConfigPreview, &'static str> {
    let mut result = ConfigPreview::default();
    let mut section = "";
    let mut seen: Vec<(&str, &str)> = Vec::new();
    for line in config.split(|&byte| byte == b'\n') {
        let content = line.split(|&byte| byte == b'#').next().unwrap_or_default();
        let line = std::str::from_utf8(content)
            .map_err(|_| CONFIG_INVALID)?
            .trim();
        if line.is_empty() {
            continue;
        }
        if line.starts_with('[') {
            section = match (section, line) {
                ("", INTERFACE_SECTION) => INTERFACE_SECTION,
                (INTERFACE_SECTION, PEER_SECTION) => PEER_SECTION,
                _ => return Err(CONFIG_INVALID),
            };
            continue;
        }
        let Some((key, value)) = line.split_once('=') else {
            return Err(CONFIG_INVALID);
        };
        let (key, value) = (key.trim(), value.trim());
        let option = (section, key);
        if key.is_empty()
            || value.is_empty()
            || !CONFIG_OPTIONS.contains(&option)
            || (seen.contains(&option) && !REPEATABLE_OPTIONS.contains(&key))
        {
            return Err(CONFIG_INVALID);
        }
        seen.push(option);
        match option {
            (INTERFACE_SECTION, "PrivateKey") => {
                let mut decoded = Zeroizing::new([0u8; 33]);
                result.private_key_format_valid =
                    value.len() == 44 && STANDARD.decode_slice(value, &mut decoded[..]) == Ok(32);
            }
            (INTERFACE_SECTION, "Address") => {
                if let Some(prefixes) = safe_prefixes(value) {
                    if let Some(existing) = &mut result.address {
                        existing.push_str(", ");
                        existing.push_str(&prefixes);
                    } else {
                        result.address = Some(prefixes);
                    }
                }
            }
            (PEER_SECTION, "Endpoint") => {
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
            (PEER_SECTION, "PublicKey") => {
                if value.len() == 44 && STANDARD.decode(value).is_ok_and(|key| key.len() == 32) {
                    result.peer_public_key = Some(format!("{}…{}", &value[..8], &value[40..]));
                }
            }
            (PEER_SECTION, "AllowedIPs") => result.allowed_ips = safe_prefixes(value),
            (PEER_SECTION, "PersistentKeepalive") => result.keepalive = value.parse().ok(),
            _ => {}
        }
    }
    Ok(result)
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
    read_config(&path).map(Some)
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
    let page = pending.page()?;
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
        let summary = preview(&config)?;
        Ok(pending.insert(page, slot, config)?.then_some(summary))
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
    let mut pending = pending
        .0
        .lock()
        .map_err(|_| CONFIG_UNREADABLE.to_string())?;
    if let Some(role) = stage_role.as_deref() {
        let slot = slot_key(Some(role))?;
        pending.slots.remove(slot);
    } else {
        pending.slots.clear();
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
        let config = pending.slots.get(slot).ok_or(CONFIG_NOT_LOADED)?;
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

// Non-blocking on unix: a FIFO with no writer would hold the open forever. Its type is read from
// the opened handle, so nothing can be swapped in after the check.
fn open_config(path: &Path) -> std::io::Result<File> {
    let mut options = OpenOptions::new();
    options.read(true);
    #[cfg(unix)]
    std::os::unix::fs::OpenOptionsExt::custom_flags(&mut options, libc::O_NONBLOCK);
    options.open(path)
}

fn read_config(path: &Path) -> Result<Zeroizing<Vec<u8>>, String> {
    let file = open_config(path).map_err(|_| CONFIG_UNREADABLE)?;
    let metadata = file.metadata().map_err(|_| CONFIG_UNREADABLE)?;
    if !metadata.is_file() {
        return Err(CONFIG_UNREADABLE.into());
    }
    if metadata.len() > MAX_CONFIG as u64 {
        return Err(CONFIG_TOO_LARGE.into());
    }

    let mut config = Zeroizing::new(Vec::with_capacity(MAX_CONFIG + 1));
    file.take(MAX_CONFIG as u64 + 1)
        .read_to_end(&mut config)
        .map_err(|_| CONFIG_UNREADABLE)?;

    if config.len() > MAX_CONFIG {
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

#[cfg(test)]
mod tests {
    use super::*;
    use std::{
        fs,
        path::PathBuf,
        time::{SystemTime, UNIX_EPOCH},
    };

    fn valid_config(key: &str) -> String {
        format!(
            concat!(
                "[Interface]\nPrivateKey = {key}\nAddress = 10.0.0.2/32\nDNS = 1.1.1.1\n",
                "Address = 10.0.0.3/32\n[Peer]\nPublicKey = {key}\n",
                "Endpoint = 198.51.100.7:51820\nAllowedIPs = 0.0.0.0/0\n",
                "PersistentKeepalive = 25 # comment\n"
            ),
            key = key
        )
    }

    #[test]
    fn preview_exposes_only_safe_fields() {
        let key = STANDARD.encode([42u8; 32]);
        let config = format!(
            concat!(
                "[Interface]\nPrivateKey = do-not-return-this\nAddress = 10.0.0.2/32\n",
                "[Peer]\nPublicKey = {}\nEndpoint = 198.51.100.7:51820\n",
                "AllowedIPs = 0.0.0.0/0\nPersistentKeepalive = 25\n",
                "PresharedKey = do-not-return-this"
            ),
            key
        );
        let result = preview(config.as_bytes()).unwrap();
        assert!(!result.private_key_format_valid);
        assert_eq!(result.address.as_deref(), Some("10.0.0.2/32"));
        assert_eq!(result.endpoint.as_deref(), Some("198.51.100.7:51820"));
        assert_eq!(result.allowed_ips.as_deref(), Some("0.0.0.0/0"));
        assert_eq!(result.keepalive, Some(25));
        let serialized = serde_json::to_string(&result).unwrap();
        assert!(!serialized.contains("do-not-return-this"));
        assert!(!serialized.contains(&key));
        let config = format!("[Interface]\nPrivateKey = {key}\n");
        let result = preview(config.as_bytes()).unwrap();
        assert!(result.private_key_format_valid);
        assert!(!serde_json::to_string(&result).unwrap().contains(&key));
        assert!(
            preview(b"[Interface]\nAddress = not-an-address\n[Peer]\nEndpoint = bad host:25")
                .unwrap()
                .endpoint
                .is_none()
        );
    }

    #[test]
    fn preview_accepts_what_the_helper_accepts() {
        let key = STANDARD.encode([42u8; 32]);
        let config = valid_config(&key);
        let result = preview(config.as_bytes()).unwrap();
        assert!(result.private_key_format_valid);
        assert_eq!(result.address.as_deref(), Some("10.0.0.2/32, 10.0.0.3/32"));
        assert!(preview(config.replace('\n', "\r\n").as_bytes()).is_ok());
        assert!(preview(format!("# header\n\n  {config}").as_bytes()).is_ok());
        let mut latin1 = b"# M\xfcnchen\n".to_vec();
        latin1.extend_from_slice(config.as_bytes());
        latin1.extend_from_slice(b"# \xe9t\xe9\n");
        let result = preview(&latin1).unwrap();
        assert!(result.private_key_format_valid);
        assert_eq!(result.keepalive, Some(25));
    }

    #[test]
    fn preview_refuses_what_the_helper_refuses() {
        let key = STANDARD.encode([42u8; 32]);
        let config = valid_config(&key);
        let refused = [
            ("byte-order mark", format!("\u{feff}{config}")),
            (
                "byte-order mark before a comment",
                format!("\u{feff}# x\n{config}"),
            ),
            (
                "second [Peer]",
                format!("{config}[Peer]\nPublicKey = {key}\n"),
            ),
            (
                "second [Peer] with a comment",
                format!("{config} [Peer] # again\n"),
            ),
            ("unsupported section", format!("{config}[Other]\n")),
            ("lower-case section", config.replace("[Peer]", "[peer]")),
            ("[Interface] after [Peer]", format!("{config}[Interface]\n")),
            ("[Peer] before [Interface]", format!("[Peer]\n{config}")),
            (
                "second [Interface]",
                config.replacen("[Interface]\n", "[Interface]\n[Interface]\n", 1),
            ),
            ("entry before a section", format!("MTU = 1420\n{config}")),
            ("entry without '='", config.replace("DNS = 1.1.1.1", "DNS")),
            (
                "entry without a value",
                config.replace("DNS = 1.1.1.1", "DNS ="),
            ),
            (
                "entry without a key",
                config.replace("DNS = 1.1.1.1", "= 1.1.1.1"),
            ),
            ("unsupported option", format!("{config}PostUp = true\n")),
            (
                "option in the wrong section",
                format!("{config}MTU = 1420\n"),
            ),
            (
                "repeated option",
                config.replace(
                    "AllowedIPs = 0.0.0.0/0",
                    "AllowedIPs = 0.0.0.0/0\nAllowedIPs = ::/0",
                ),
            ),
            ("repeated key", format!("{config}PublicKey = {key}\n")),
        ];
        for (case, config) in refused {
            assert_eq!(
                preview(config.as_bytes()).err(),
                Some(CONFIG_INVALID),
                "{case}"
            );
        }
        let mut utf16 = vec![0xff, 0xfe];
        utf16.extend(config.encode_utf16().flat_map(u16::to_le_bytes));
        let mut outside_comment = config.clone().into_bytes();
        outside_comment.extend_from_slice(b"MTU = 1420\xff\n");
        for (case, config) in [
            ("UTF-16 file", utf16),
            ("non-UTF-8 byte outside a comment", outside_comment),
            (
                "binary file",
                vec![0x7f, b'E', b'L', b'F', 0x02, 0x01, 0x00, 0xff],
            ),
        ] {
            assert_eq!(preview(&config).err(), Some(CONFIG_INVALID), "{case}");
        }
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
            read_config(&scratch.file("ok.conf", config))
                .unwrap()
                .as_slice(),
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
            let (sent, read) = std::sync::mpsc::channel();
            std::thread::spawn(move || sent.send(read_config(&fifo).map(|_| ())));
            assert_eq!(
                read.recv_timeout(std::time::Duration::from_secs(5))
                    .unwrap(),
                Err(CONFIG_UNREADABLE.to_string())
            );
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
        let page = pending.page().unwrap();
        for role in ["entry", "exit"] {
            let config = Zeroizing::new(format!("{role}-conf").into_bytes());
            assert!(pending
                .insert(page, slot_key(Some(role)).unwrap(), config)
                .unwrap());
        }
        {
            let map = &mut pending.0.lock().unwrap().slots;
            assert_eq!(map.get("entry").unwrap().as_slice(), b"entry-conf");
            assert_eq!(map.get("exit").unwrap().as_slice(), b"exit-conf");
            map.remove("entry");
            assert!(!map.contains_key("entry"));
            assert!(map.contains_key("exit"));
        }
        pending.clear();
        assert!(pending.0.lock().unwrap().slots.is_empty());
    }

    #[test]
    fn a_config_read_for_a_page_since_reloaded_is_not_kept() {
        let pending = PendingConfig::default();
        let page = pending.page().unwrap();
        pending.clear();
        let config = Zeroizing::new(b"read-before-the-reload".to_vec());
        assert!(!pending.insert(page, "single", config).unwrap());
        assert!(pending.0.lock().unwrap().slots.is_empty());

        let page = pending.page().unwrap();
        let config = Zeroizing::new(b"read-for-this-page".to_vec());
        assert!(pending.insert(page, "single", config).unwrap());
    }
}
