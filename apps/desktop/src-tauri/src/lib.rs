mod controller;
mod wireguard_import;

use controller::ControllerSupervisor;
use std::sync::Arc;
use tauri::Manager;

pub fn run() {
    tauri::Builder::default()
        .plugin(tauri_plugin_shell::init())
        .plugin(tauri_plugin_dialog::init())
        .manage(Arc::new(ControllerSupervisor::default()))
        .invoke_handler(tauri::generate_handler![
            controller::controller_request,
            wireguard_import::import_wireguard_config
        ])
        .build(tauri::generate_context!())
        .expect("Could not build EgressLab")
        .run(|app, event| {
            if let tauri::RunEvent::Exit = event {
                app.state::<Arc<ControllerSupervisor>>().shutdown();
            }
        });
}
