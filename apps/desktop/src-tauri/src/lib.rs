mod clipboard;
mod controller;
mod wireguard_import;

use clipboard::CopiedSecret;
use controller::{allows_navigation, ControllerSupervisor, NAVIGATION_GUARD};
use std::sync::Arc;
use tauri::{plugin, webview::PageLoadEvent, Manager};
use wireguard_import::PendingConfig;

pub fn run() {
    tauri::Builder::default()
        .plugin(tauri_plugin_shell::init())
        .plugin(tauri_plugin_dialog::init())
        .plugin(
            plugin::Builder::<tauri::Wry>::new(NAVIGATION_GUARD)
                .on_navigation(|webview, url| {
                    let dev_url = tauri::is_dev()
                        .then(|| webview.config().build.dev_url.clone())
                        .flatten();
                    allows_navigation(url, dev_url.as_ref())
                })
                .build(),
        )
        .manage(Arc::new(ControllerSupervisor::default()))
        .manage(Arc::new(PendingConfig::default()))
        .manage(Arc::new(CopiedSecret::default()))
        .on_page_load(|webview, payload| {
            if payload.event() == PageLoadEvent::Started {
                webview.state::<Arc<PendingConfig>>().clear();
            }
        })
        .invoke_handler(tauri::generate_handler![
            controller::controller_request,
            clipboard::expire_copied_secret,
            wireguard_import::prepare_wireguard_config,
            wireguard_import::stage_wireguard_config,
            wireguard_import::discard_wireguard_config
        ])
        .build(tauri::generate_context!())
        .expect("Could not build EgressLab")
        .run(|app, event| {
            if let tauri::RunEvent::Exit = event {
                app.state::<Arc<CopiedSecret>>().clear_at_exit();
                app.state::<Arc<ControllerSupervisor>>().shutdown();
            }
        });
}
