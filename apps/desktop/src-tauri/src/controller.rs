use serde::Deserialize;
use serde_json::{json, Value};
use std::{
    collections::HashMap,
    io::{BufRead, BufReader, ErrorKind, Read, Write},
    ops::RangeInclusive,
    process::{Child, Command, Stdio},
    sync::{
        atomic::{AtomicBool, AtomicU64, Ordering},
        mpsc, Arc, Condvar, Mutex,
    },
    thread,
    time::{Duration, Instant},
};
use tauri::{AppHandle, State, Url, WebviewWindow};
use tauri_plugin_shell::ShellExt;
use zeroize::{Zeroize, Zeroizing};

const MAX_REQUEST: usize = 32 * 1024;
const MAX_RESPONSE: usize = 1024 * 1024 + 1024;
const REQUEST_TIMEOUT: Duration = Duration::from_secs(15);
const IPC_VERSION: u64 = 2;
const REPLY_STATUSES: RangeInclusive<u64> = 200..=599;

// The controller's cap too (maxDesktopInFlight): past it a request waits here, its deadline running.
const MAX_IN_FLIGHT: usize = 8;

const SIDECAR: &str = "egresslab-controller";
const DESKTOP_FLAG: &str = "-desktop";

// The only window whose commands are answered.
pub(crate) const MAIN_WINDOW: &str = "main";

// The controller's exit status when another controller holds the data directory.
const EXIT_CONTROLLER_RUNNING: i32 = 3;
const EXIT_STATUS_WAIT: Duration = Duration::from_millis(500);
const EXIT_STATUS_POLL: Duration = Duration::from_millis(20);
const SHUTDOWN_GRACE: Duration = Duration::from_secs(1);

// The origin the app is served from: tauri://localhost, on Windows http(s)://tauri.localhost.
const APP_SCHEME: &str = "tauri";
const APP_HOST: &str = "localhost";
const WINDOWS_APP_SCHEMES: &[&str] = &["http", "https"];
const WINDOWS_APP_HOST: &str = "tauri.localhost";
pub(crate) const NAVIGATION_GUARD: &str = "navigation-guard";

pub(crate) const WINDOW_NOT_AUTHORIZED: &str = "Window is not authorized";
const REQUEST_EXPIRED: &str = "Controller busy; the request expired before it was sent";
const REQUEST_TIMED_OUT: &str = "Controller unavailable or request timed out";
const CONTROLLER_STOPPED: &str = "Controller stopped";
const CONTROLLER_EXITED: &str = "Controller exited";
const CONTROLLER_READ_FAILED: &str = "Controller read failed";
const SUPERVISOR_UNAVAILABLE: &str = "Controller supervisor unavailable";
const SHUTTING_DOWN: &str = "Application is shutting down";

type Reply = Result<Value, String>;
type Job = (u64, Zeroizing<Vec<u8>>, Instant);

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub struct DesktopRequest {
    method: String,
    path: String,
    body: Value,
}

impl DesktopRequest {
    pub(crate) fn new(method: &str, path: &str, body: Value) -> Self {
        Self {
            method: method.into(),
            path: path.into(),
            body,
        }
    }

    #[cfg(test)]
    pub(crate) fn into_body(self) -> Value {
        self.body
    }

    fn encode(self, id: u64) -> Result<Zeroizing<Vec<u8>>, String> {
        let mut payload = json!({
            "version": IPC_VERSION,
            "id": id,
            "method": self.method,
            "path": self.path
        });
        payload["body"] = self.body;

        let body = &payload["body"];
        let sensitive = body.get("config").is_some() || body.get("authentication").is_some();
        let mut bytes = Zeroizing::new(Vec::with_capacity(if sensitive {
            MAX_REQUEST
        } else {
            512
        }));
        let encoded = serde_json::to_writer(&mut *bytes, &payload);
        if let Some(Value::String(config)) = payload["body"].get_mut("config") {
            config.zeroize();
        }
        if let Some(Value::String(password)) = payload["body"]
            .get_mut("authentication")
            .and_then(|auth| auth.get_mut("password"))
        {
            password.zeroize();
        }
        encoded.map_err(|_| "Could not encode request")?;

        if bytes.len() + 1 >= MAX_REQUEST {
            return Err("Request too large".into());
        }

        bytes.push(b'\n');

        Ok(bytes)
    }
}

// Expired leaves the controller running; Failed retires it.
enum Outcome {
    Reply(Value),
    Expired,
    Failed(String),
}

struct Waiter {
    sent: bool,
    reply: mpsc::Sender<Outcome>,
}

#[derive(Default)]
struct Pending {
    waiters: HashMap<u64, Waiter>,
    // Set once, when the session ends; no request is taken after.
    ended: Option<String>,
    // The pipe broke (EOF, a failed read or write): the controller is exiting on its own.
    lost: bool,
}

// What the requesters, the writer and the reader of one session share. Every outcome is sent with
// the lock held, so a requester that finds its waiter gone finds its outcome already sent.
#[derive(Default)]
struct Shared {
    pending: Mutex<Pending>,
    freed: Condvar,
}

impl Shared {
    // The writer's last check before it sends a request.
    fn claim(&self, id: u64, deadline: Instant) -> bool {
        let Ok(mut pending) = self.pending.lock() else {
            return false;
        };

        if Instant::now() >= deadline {
            if let Some(waiter) = pending.waiters.remove(&id) {
                let _ = waiter.reply.send(Outcome::Expired);
                self.freed.notify_all();
            }

            return false;
        }

        match pending.waiters.get_mut(&id) {
            Some(waiter) => {
                waiter.sent = true;
                true
            }
            None => false,
        }
    }

    // False for a reply to no request sent.
    fn answer(&self, id: u64, reply: Value) -> bool {
        let Ok(mut pending) = self.pending.lock() else {
            return false;
        };

        // Keep stdout open while the controller finishes responding and tears down its listeners.
        if pending.ended.is_some() {
            return true;
        }

        if !pending.waiters.get(&id).is_some_and(|waiter| waiter.sent) {
            return false;
        }

        if let Some(waiter) = pending.waiters.remove(&id) {
            let _ = waiter.reply.send(Outcome::Reply(reply));
            self.freed.notify_all();
        }

        true
    }

    fn forget(&self, id: u64) {
        if let Ok(mut pending) = self.pending.lock() {
            pending.waiters.remove(&id);
            self.freed.notify_all();
        }
    }

    fn end(&self, reason: &str, lost: bool) {
        let Ok(mut pending) = self.pending.lock() else {
            return;
        };

        if pending.ended.is_none() {
            pending.lost = lost;
        }

        let reason = pending.ended.get_or_insert_with(|| reason.into()).clone();

        for (_, waiter) in pending.waiters.drain() {
            let _ = waiter.reply.send(Outcome::Failed(reason.clone()));
        }

        self.freed.notify_all();
    }

    fn lost(&self) -> bool {
        self.pending.lock().is_ok_and(|pending| pending.lost)
    }
}

fn read_reply(output: &mut impl BufRead) -> Result<(u64, Value), &'static str> {
    let mut line = Vec::new();

    let read = output
        .take(MAX_RESPONSE as u64)
        .read_until(b'\n', &mut line)
        .map_err(|_| CONTROLLER_READ_FAILED)?;

    if read == 0 {
        return Err(CONTROLLER_EXITED);
    }

    if line.last() != Some(&b'\n') {
        return Err("Incomplete or oversized response");
    }

    let value: Value = serde_json::from_slice(&line).map_err(|_| "Invalid controller response")?;

    let Value::Object(mut fields) = value else {
        return Err("Unsupported controller response");
    };

    let version = fields.get("version").and_then(Value::as_u64);
    let id = fields.get("id").and_then(Value::as_u64);
    let status = fields
        .get("status")
        .and_then(Value::as_u64)
        .filter(|status| REPLY_STATUSES.contains(status));

    match (version, id, status, fields.remove("body")) {
        (Some(IPC_VERSION), Some(id), Some(status), Some(body)) => {
            Ok((id, json!({ "status": status, "body": body })))
        }
        _ => Err("Unsupported controller response"),
    }
}

// One controller process. Requests go out through one writer thread and replies come back through
// one reader thread, in the order they finish; each requester waits for its own.
struct ControllerSession {
    child: Option<Arc<Mutex<Child>>>,
    shared: Arc<Shared>,
    jobs: Mutex<Option<mpsc::Sender<Job>>>,
}

impl ControllerSession {
    fn start(app: &AppHandle) -> Result<Self, String> {
        let command: Command = app
            .shell()
            .sidecar(SIDECAR)
            .map_err(|err| match err {
                #[cfg(target_os = "macos")]
                tauri_plugin_shell::Error::Io(err) if err.kind() == ErrorKind::InvalidData => {
                    "Open EgressLab.app directly from a path without symbolic links".to_string()
                }
                _ => "Could not locate the controller beside the app".to_string(),
            })?
            .into();

        Self::spawn(command)
    }

    fn spawn(mut command: Command) -> Result<Self, String> {
        let mut child = command
            .arg(DESKTOP_FLAG)
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::inherit())
            .spawn()
            .map_err(|err| match err.kind() {
                ErrorKind::NotFound => "Controller sidecar is missing".to_string(),
                _ => "Could not start controller".to_string(),
            })?;

        let (Some(input), Some(output)) = (child.stdin.take(), child.stdout.take()) else {
            let _ = child.kill();
            let _ = child.wait();
            return Err("Controller pipes unavailable".into());
        };

        Self::connect(input, output, Some(child))
    }

    fn connect(
        mut input: impl Write + Send + 'static,
        output: impl Read + Send + 'static,
        child: Option<Child>,
    ) -> Result<Self, String> {
        let (jobs, queue) = mpsc::channel::<Job>();

        // Dropped on an error below, it stops the child.
        let session = Self {
            child: child.map(|child| Arc::new(Mutex::new(child))),
            shared: Arc::default(),
            jobs: Mutex::new(Some(jobs)),
        };

        let writing = Arc::clone(&session.shared);

        thread::Builder::new()
            .name("controller-ipc-write".into())
            .spawn(move || {
                for (id, request, deadline) in queue {
                    if !writing.claim(id, deadline) {
                        continue;
                    }

                    if input
                        .write_all(&request)
                        .and_then(|()| input.flush())
                        .is_err()
                    {
                        writing.end("Controller write failed", true);
                        break;
                    }
                }
            })
            .map_err(|_| "Could not start IPC worker".to_string())?;

        let reading = Arc::clone(&session.shared);

        thread::Builder::new()
            .name("controller-ipc-read".into())
            .spawn(move || {
                let mut output = BufReader::new(output);

                loop {
                    let (reason, lost) = match read_reply(&mut output) {
                        Ok((id, reply)) => {
                            if reading.answer(id, reply) {
                                continue;
                            }

                            ("Unexpected controller reply", false)
                        }
                        Err(reason) => (
                            reason,
                            reason == CONTROLLER_EXITED || reason == CONTROLLER_READ_FAILED,
                        ),
                    };

                    reading.end(reason, lost);
                    break;
                }
            })
            .map_err(|_| "Could not start IPC worker".to_string())?;

        Ok(session)
    }

    #[cfg(test)]
    fn request(&self, request: DesktopRequest, deadline: Instant) -> Reply {
        static NEXT: AtomicU64 = AtomicU64::new(1);
        let id = NEXT.fetch_add(1, Ordering::Relaxed);

        match self.send(id, request.encode(id)?, deadline) {
            Outcome::Reply(reply) => Ok(reply),
            Outcome::Expired => Err(REQUEST_EXPIRED.into()),
            Outcome::Failed(error) => Err(error),
        }
    }

    fn send(&self, id: u64, request: Zeroizing<Vec<u8>>, deadline: Instant) -> Outcome {
        let (reply, outcome) = mpsc::channel();

        {
            let Ok(mut pending) = self.shared.pending.lock() else {
                return Outcome::Failed(SUPERVISOR_UNAVAILABLE.into());
            };

            loop {
                if let Some(reason) = &pending.ended {
                    return Outcome::Failed(reason.clone());
                }

                let left = deadline.saturating_duration_since(Instant::now());

                if left.is_zero() {
                    return Outcome::Expired;
                }

                if pending.waiters.len() < MAX_IN_FLIGHT {
                    break;
                }

                pending = match self.shared.freed.wait_timeout(pending, left) {
                    Ok((pending, _)) => pending,
                    Err(_) => return Outcome::Failed(SUPERVISOR_UNAVAILABLE.into()),
                };
            }

            pending.waiters.insert(id, Waiter { sent: false, reply });
        }

        let queued = self.jobs.lock().is_ok_and(|jobs| {
            jobs.as_ref()
                .is_some_and(|jobs| jobs.send((id, request, deadline)).is_ok())
        });

        if !queued {
            self.shared.forget(id);
            return Outcome::Failed("Controller is offline".into());
        }

        match outcome.recv_timeout(deadline.saturating_duration_since(Instant::now())) {
            Ok(outcome) => outcome,
            Err(mpsc::RecvTimeoutError::Timeout) => self.overdue(id, &outcome),
            Err(mpsc::RecvTimeoutError::Disconnected) => Outcome::Failed(CONTROLLER_STOPPED.into()),
        }
    }

    // Past its deadline, a request never sent expires; one sent and unanswered retires the controller,
    // taken to be stuck.
    fn overdue(&self, id: u64, outcome: &mpsc::Receiver<Outcome>) -> Outcome {
        let Ok(mut pending) = self.shared.pending.lock() else {
            return Outcome::Failed(SUPERVISOR_UNAVAILABLE.into());
        };

        match pending.waiters.get(&id).map(|waiter| waiter.sent) {
            Some(false) => {
                pending.waiters.remove(&id);
                self.shared.freed.notify_all();
                Outcome::Expired
            }
            Some(true) => Outcome::Failed(REQUEST_TIMED_OUT.into()),
            None => outcome
                .try_recv()
                .unwrap_or_else(|_| Outcome::Failed(CONTROLLER_STOPPED.into())),
        }
    }

    // Why a controller that failed a request stopped, when it says so through its exit status.
    fn exit_reason(&self) -> Option<String> {
        let child = self.child.as_ref()?;
        let deadline = Instant::now() + EXIT_STATUS_WAIT;

        loop {
            if let Some(status) = child.lock().ok()?.try_wait().ok()? {
                return (status.code() == Some(EXIT_CONTROLLER_RUNNING)).then(|| {
                    "Another EgressLab controller is using this data directory. Stop it, then retry."
                        .to_string()
                });
            }

            if Instant::now() >= deadline {
                return None;
            }

            thread::sleep(EXIT_STATUS_POLL);
        }
    }

    // No request is taken or written after this, and requesters still waiting fail at once.
    fn close(&self) {
        if let Ok(mut jobs) = self.jobs.lock() {
            jobs.take();
        }

        self.shared.end(CONTROLLER_STOPPED, false);
    }

    fn stop(&self) {
        self.close();

        if let Some(child) = &self.child {
            if let Ok(mut child) = child.lock() {
                let deadline = Instant::now() + SHUTDOWN_GRACE;
                while let Ok(None) = child.try_wait() {
                    if Instant::now() >= deadline {
                        break;
                    }
                    thread::sleep(EXIT_STATUS_POLL);
                }
                if matches!(child.try_wait(), Ok(Some(_))) {
                    return;
                }
                let _ = child.kill();
                let _ = child.wait();
            }
        }
    }
}

impl Drop for ControllerSession {
    fn drop(&mut self) {
        self.stop();
    }
}

pub struct ControllerSupervisor {
    session: Mutex<Option<Arc<ControllerSession>>>,
    next_id: AtomicU64,
    closing: AtomicBool,
    timeout: Duration,
}

impl Default for ControllerSupervisor {
    fn default() -> Self {
        Self {
            session: Mutex::default(),
            next_id: AtomicU64::default(),
            closing: AtomicBool::default(),
            timeout: REQUEST_TIMEOUT,
        }
    }
}

impl ControllerSupervisor {
    pub(crate) fn request(&self, app: &AppHandle, request: DesktopRequest) -> Reply {
        self.request_with(|| ControllerSession::start(app), request)
    }

    fn request_with(
        &self,
        start: impl FnOnce() -> Result<ControllerSession, String>,
        request: DesktopRequest,
    ) -> Reply {
        let id = self.next_id.fetch_add(1, Ordering::Relaxed) + 1;
        let request = request.encode(id)?;

        let deadline = Instant::now() + self.timeout;

        let session = self.running(start, deadline)?;

        match session.send(id, request, deadline) {
            Outcome::Reply(reply) => Ok(reply),
            Outcome::Expired => Err(REQUEST_EXPIRED.into()),
            Outcome::Failed(error) => Err(self.retire(&session).unwrap_or(error)),
        }
    }

    // The running session, or a new one; the lock is held only while one starts.
    fn running(
        &self,
        start: impl FnOnce() -> Result<ControllerSession, String>,
        deadline: Instant,
    ) -> Result<Arc<ControllerSession>, String> {
        let mut session = self.session.lock().map_err(|_| SUPERVISOR_UNAVAILABLE)?;

        if self.closing.load(Ordering::Acquire) {
            return Err(SHUTTING_DOWN.into());
        }

        if Instant::now() >= deadline {
            return Err(REQUEST_EXPIRED.into());
        }

        if let Some(running) = session.as_ref() {
            return Ok(Arc::clone(running));
        }

        let started = Arc::new(start()?);

        if self.closing.load(Ordering::Acquire) {
            started.stop();
            return Err(SHUTTING_DOWN.into());
        }

        *session = Some(Arc::clone(&started));

        Ok(started)
    }

    // Under the lock a start takes: a request meanwhile waits for the failed controller to stop,
    // rather than start one that the data directory's lock refuses. Only the session that failed is
    // taken out: a request on an older one must not stop the controller that replaced it.
    fn retire(&self, session: &Arc<ControllerSession>) -> Option<String> {
        let mut current = self.session.lock().ok();

        session.close();

        // Only a controller exiting on its own has a status worth waiting for.
        let reason = if session.shared.lost() {
            session.exit_reason()
        } else {
            None
        };

        session.stop();

        if let Some(current) = current.as_mut() {
            if current
                .as_ref()
                .is_some_and(|current| Arc::ptr_eq(current, session))
            {
                current.take();
            }
        }

        reason
    }

    pub fn shutdown(&self) {
        self.closing.store(true, Ordering::Release);

        let running = self
            .session
            .lock()
            .ok()
            .and_then(|mut session| session.take());

        if let Some(session) = running {
            session.stop();
        }
    }
}

// The webview stays on the app's origin, or the dev server's in a development build.
pub(crate) fn allows_navigation(url: &Url, dev_url: Option<&Url>) -> bool {
    let bundled = if cfg!(windows) {
        WINDOWS_APP_SCHEMES.contains(&url.scheme()) && url.host_str() == Some(WINDOWS_APP_HOST)
    } else {
        url.scheme() == APP_SCHEME && url.host_str() == Some(APP_HOST)
    };
    (bundled && url.port().is_none()) || dev_url.is_some_and(|dev| dev.origin() == url.origin())
}

#[tauri::command]
pub async fn controller_request(
    app: AppHandle,
    window: WebviewWindow,
    supervisor: State<'_, Arc<ControllerSupervisor>>,
    request: DesktopRequest,
) -> Reply {
    if window.label() != MAIN_WINDOW {
        return Err(WINDOW_NOT_AUTHORIZED.into());
    }

    let supervisor = Arc::clone(supervisor.inner());

    tauri::async_runtime::spawn_blocking(move || supervisor.request(&app, request))
        .await
        .map_err(|_| "Controller task failed".to_string())?
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::{
        fs,
        io::PipeWriter,
        path::PathBuf,
        time::{SystemTime, UNIX_EPOCH},
    };

    fn sidecar() -> PathBuf {
        let path = PathBuf::from(env!("CARGO_MANIFEST_DIR"))
            .join("binaries")
            .join(format!(
                "{SIDECAR}-{}{}",
                env!("EGRESSLAB_TARGET_TRIPLE"),
                std::env::consts::EXE_SUFFIX
            ));

        assert!(path.is_file(), "run `yarn build:sidecar` first");

        path
    }

    struct ScratchDir(PathBuf);

    impl ScratchDir {
        fn new(name: &str) -> Self {
            let nanos = SystemTime::now()
                .duration_since(UNIX_EPOCH)
                .unwrap()
                .as_nanos();
            let dir = std::env::temp_dir().join(format!(
                "egresslab-desktop-{name}-{}-{nanos}",
                std::process::id()
            ));

            fs::create_dir_all(&dir).unwrap();

            Self(dir)
        }
    }

    impl Drop for ScratchDir {
        fn drop(&mut self) {
            let _ = fs::remove_dir_all(&self.0);
        }
    }

    fn controller(data: &ScratchDir) -> Command {
        let mut command = Command::new(sidecar());
        command.env("EGRESSLAB_DATA_DIR", &data.0);
        command
    }

    fn call(session: &ControllerSession, method: &str, path: &str, body: Value) -> Value {
        session
            .request(
                DesktopRequest {
                    method: method.into(),
                    path: path.into(),
                    body,
                },
                Instant::now() + REQUEST_TIMEOUT,
            )
            .unwrap()
    }

    fn get(path: &str) -> DesktopRequest {
        DesktopRequest::new("GET", path, Value::Null)
    }

    fn health() -> DesktopRequest {
        get("/health")
    }

    // A controller over pipes that the test answers by hand.
    struct Fake {
        requests: mpsc::Receiver<Value>,
        replies: PipeWriter,
    }

    impl Fake {
        fn session() -> (ControllerSession, Fake) {
            Self::with(None)
        }

        // child is only stopped with the session: the test answers over the pipes.
        fn with(child: Option<Child>) -> (ControllerSession, Fake) {
            let (fake_input, session_output) = std::io::pipe().unwrap();
            let (session_input, fake_output) = std::io::pipe().unwrap();
            let (sent, requests) = mpsc::channel();

            thread::spawn(move || {
                for line in BufReader::new(fake_input).lines() {
                    let Ok(line) = line else { break };

                    if sent.send(serde_json::from_str(&line).unwrap()).is_err() {
                        break;
                    }
                }
            });

            let session = ControllerSession::connect(session_output, session_input, child).unwrap();

            (
                session,
                Fake {
                    requests,
                    replies: fake_output,
                },
            )
        }

        fn next(&self) -> Value {
            self.requests
                .recv_timeout(Duration::from_secs(5))
                .expect("no request")
        }

        fn idle(&self, wait: Duration) -> bool {
            self.requests.recv_timeout(wait).is_err()
        }

        fn write(&mut self, reply: Value) {
            let mut line = serde_json::to_vec(&reply).unwrap();
            line.push(b'\n');
            self.replies.write_all(&line).unwrap();
        }

        fn answer(&mut self, request: &Value, body: Value) {
            self.write(
                json!({ "version": IPC_VERSION, "id": request["id"], "status": 200, "body": body }),
            );
        }
    }

    fn requested(
        session: &Arc<ControllerSession>,
        path: &str,
        wait: Duration,
    ) -> thread::JoinHandle<Reply> {
        let session = Arc::clone(session);
        let path = path.to_string();

        thread::spawn(move || session.request(get(&path), Instant::now() + wait))
    }

    #[test]
    fn carries_the_largest_import() {
        let data = ScratchDir::new("import");
        let session = ControllerSession::spawn(controller(&data)).unwrap();

        let config = "a".repeat(16 * 1024);
        let encoded = {
            use base64::{engine::general_purpose::STANDARD, Engine};
            STANDARD.encode(config.as_bytes())
        };

        let reply = call(
            &session,
            "POST",
            "/operations",
            json!({
                "kind": "import_wireguard",
                "profile_id": "profile_0123456789abcdef",
                "runtime_id": "runtime_0123456789abcdef0123456789abcdef",
                "config": encoded,
            }),
        );

        assert_eq!(reply["status"], 404);
        assert_eq!(reply["body"]["error"]["code"], "PROFILE_NOT_FOUND");
    }

    #[test]
    fn manages_profiles_and_refuses_activation() {
        let data = ScratchDir::new("profiles");
        let session = ControllerSession::spawn(controller(&data)).unwrap();

        let created = call(
            &session,
            "POST",
            "/profiles",
            json!({ "name": "Desktop Test" }),
        );
        assert_eq!(created["status"], 201);

        let id = created["body"]["id"].as_str().unwrap().to_string();

        let listed = call(&session, "GET", "/profiles", Value::Null);
        assert_eq!(listed["status"], 200);
        assert_eq!(listed["body"]["items"].as_array().unwrap().len(), 1);

        let start = call(
            &session,
            "POST",
            "/endpoints/proxy_0123456789abcdef/start",
            Value::Null,
        );
        assert_eq!(start["status"], 403);
        assert_eq!(start["body"]["error"]["code"], "IPC_OPERATION_DENIED");

        drop(session);

        // A new controller reads what the previous one saved.
        let session = ControllerSession::spawn(controller(&data)).unwrap();

        let listed = call(&session, "GET", "/profiles", Value::Null);
        assert_eq!(listed["body"]["items"][0]["id"], id.as_str());

        let deleted = call(&session, "DELETE", &format!("/profiles/{id}"), Value::Null);
        assert_eq!(deleted["status"], 403);
        assert_eq!(deleted["body"]["error"]["code"], "IPC_OPERATION_DENIED");
    }

    // Many at once through the real controller, more than either side's cap: each reply is its own
    // request's, and the webview gets status and body only.
    #[test]
    fn answers_requests_side_by_side() {
        let data = ScratchDir::new("side-by-side");
        let supervisor = Arc::new(ControllerSupervisor::default());
        let starts = Arc::new(AtomicU64::default());

        let requests: Vec<_> = (0..24)
            .map(|i| {
                let supervisor = Arc::clone(&supervisor);
                let starts = Arc::clone(&starts);
                let command = controller(&data);

                thread::spawn(move || {
                    let request = match i % 3 {
                        0 => health(),
                        1 => get("/operations"),
                        _ => DesktopRequest::new(
                            "POST",
                            "/profiles",
                            json!({ "name": format!("Side {i}") }),
                        ),
                    };

                    let reply = supervisor
                        .request_with(
                            || {
                                starts.fetch_add(1, Ordering::Relaxed);
                                ControllerSession::spawn(command)
                            },
                            request,
                        )
                        .unwrap();

                    (i, reply)
                })
            })
            .collect();

        for request in requests {
            let (i, reply) = request.join().unwrap();
            let mut keys: Vec<_> = reply.as_object().unwrap().keys().cloned().collect();
            keys.sort();
            assert_eq!(keys, ["body", "status"]);

            match i % 3 {
                0 => assert_eq!(reply["status"], 200),
                1 => assert!(reply["body"]["items"].is_array(), "{reply}"),
                _ => {
                    assert_eq!(reply["status"], 201);
                    assert_eq!(reply["body"]["name"], format!("Side {i}"));
                }
            }
        }

        assert_eq!(starts.load(Ordering::Relaxed), 1);
    }

    #[test]
    fn replies_find_their_requests() {
        let (session, mut fake) = Fake::session();
        let session = Arc::new(session);

        let slow = requested(&session, "/runtime-targets", REQUEST_TIMEOUT);
        let first = fake.next();
        let quick = requested(&session, "/health", REQUEST_TIMEOUT);
        let second = fake.next();

        assert_eq!(first["version"], IPC_VERSION);
        assert_eq!(first["path"], "/runtime-targets");
        assert_ne!(first["id"], second["id"]);

        fake.answer(&second, json!({ "path": "/health" }));
        assert_eq!(
            quick.join().unwrap().unwrap(),
            json!({ "status": 200, "body": { "path": "/health" } })
        );
        assert!(!slow.is_finished());

        fake.answer(&first, json!({ "path": "/runtime-targets" }));
        assert_eq!(
            slow.join().unwrap().unwrap()["body"]["path"],
            "/runtime-targets"
        );
    }

    #[test]
    fn waits_for_a_slot_and_expires_unsent() {
        let (session, mut fake) = Fake::session();
        let session = Arc::new(session);

        let held: Vec<_> = (0..MAX_IN_FLIGHT)
            .map(|_| requested(&session, "/runtime-targets", REQUEST_TIMEOUT))
            .collect();
        let sent: Vec<_> = (0..MAX_IN_FLIGHT).map(|_| fake.next()).collect();

        let started = Instant::now();
        let expired = session.request(health(), Instant::now() + Duration::from_millis(300));
        assert_eq!(expired.unwrap_err(), REQUEST_EXPIRED);
        assert!(started.elapsed() >= Duration::from_millis(300));
        assert!(fake.idle(Duration::from_millis(100)), "sent past the cap");

        let waiting = requested(&session, "/health", REQUEST_TIMEOUT);
        assert!(fake.idle(Duration::from_millis(200)), "sent past the cap");

        fake.answer(&sent[0], Value::Null);
        let next = fake.next();
        assert_eq!(next["path"], "/health");
        fake.answer(&next, Value::Null);
        assert!(waiting.join().unwrap().is_ok());

        for request in &sent[1..] {
            fake.answer(request, Value::Null);
        }

        for request in held {
            assert!(request.join().unwrap().is_ok());
        }
    }

    #[test]
    fn the_writer_does_not_send_an_expired_request() {
        let shared = Shared::default();
        let (reply, outcome) = mpsc::channel();

        shared
            .pending
            .lock()
            .unwrap()
            .waiters
            .insert(1, Waiter { sent: false, reply });

        assert!(!shared.claim(1, Instant::now()));
        assert!(matches!(outcome.try_recv(), Ok(Outcome::Expired)));
        assert!(shared.pending.lock().unwrap().waiters.is_empty());
        assert!(!shared.claim(1, Instant::now() + REQUEST_TIMEOUT));
    }

    #[test]
    fn an_unexpected_reply_ends_the_session() {
        let (session, mut fake) = Fake::session();
        let session = Arc::new(session);

        let waiting = requested(&session, "/health", REQUEST_TIMEOUT);
        let request = fake.next();
        fake.write(json!({ "version": IPC_VERSION, "id": request["id"].as_u64().unwrap() + 1000, "status": 200, "body": null }));

        assert_eq!(
            waiting.join().unwrap().unwrap_err(),
            "Unexpected controller reply"
        );
        assert_eq!(
            session
                .request(health(), Instant::now() + REQUEST_TIMEOUT)
                .unwrap_err(),
            "Unexpected controller reply"
        );
    }

    #[test]
    fn a_reply_without_its_id_ends_the_session() {
        let (session, mut fake) = Fake::session();
        let session = Arc::new(session);

        let waiting = requested(&session, "/health", REQUEST_TIMEOUT);
        fake.next();
        fake.write(json!({ "version": IPC_VERSION, "status": 200, "body": null }));

        assert_eq!(
            waiting.join().unwrap().unwrap_err(),
            "Unsupported controller response"
        );
    }

    // Two requests time out on one stuck controller: both fail, and the next request starts one new
    // controller, not two.
    #[test]
    fn a_stuck_controller_is_replaced_once() {
        let supervisor = Arc::new(ControllerSupervisor {
            timeout: Duration::from_millis(300),
            ..ControllerSupervisor::default()
        });
        let fakes = Arc::new(Mutex::new(Vec::new()));

        let start = {
            let fakes = Arc::clone(&fakes);
            move || {
                let (session, fake) = Fake::session();
                fakes.lock().unwrap().push(fake);
                Ok(session)
            }
        };

        let stuck: Vec<_> = (0..2)
            .map(|_| {
                let supervisor = Arc::clone(&supervisor);
                let start = start.clone();
                thread::spawn(move || supervisor.request_with(start, health()))
            })
            .collect();

        for request in stuck {
            assert!(request.join().unwrap().is_err());
        }

        assert_eq!(fakes.lock().unwrap().len(), 1);
        assert!(supervisor.session.lock().unwrap().is_none());

        let replaced = {
            let supervisor = Arc::clone(&supervisor);
            let start = start.clone();
            thread::spawn(move || supervisor.request_with(start, health()))
        };

        let request = loop {
            if let Some(fake) = fakes.lock().unwrap().get(1) {
                break fake.next();
            }
            thread::sleep(Duration::from_millis(10));
        };
        fakes.lock().unwrap()[1].answer(&request, Value::Null);

        assert!(replaced.join().unwrap().is_ok());
        assert_eq!(fakes.lock().unwrap().len(), 2);
        assert!(supervisor.session.lock().unwrap().is_some());
    }

    #[test]
    fn retiring_an_old_session_keeps_the_new_one() {
        let supervisor = ControllerSupervisor::default();
        let (old, _old_fake) = Fake::session();
        let (new, mut new_fake) = Fake::session();
        let (old, new) = (Arc::new(old), Arc::new(new));

        *supervisor.session.lock().unwrap() = Some(Arc::clone(&new));
        assert_eq!(supervisor.retire(&old), None);

        let current = supervisor.session.lock().unwrap().clone().unwrap();
        assert!(Arc::ptr_eq(&current, &new));

        let waiting = requested(&new, "/health", REQUEST_TIMEOUT);
        let request = new_fake.next();
        new_fake.answer(&request, Value::Null);
        assert!(waiting.join().unwrap().is_ok());

        assert_eq!(
            old.request(health(), Instant::now() + REQUEST_TIMEOUT)
                .unwrap_err(),
            CONTROLLER_STOPPED
        );
    }

    // While a failed controller is retired, no request finds the slot free with that controller still
    // holding the data directory, which would refuse the next one (status 3).
    #[test]
    fn a_failed_controller_stops_before_its_slot_frees() {
        let data = ScratchDir::new("retired");
        let supervisor = Arc::new(ControllerSupervisor::default());

        let first =
            supervisor.request_with(|| ControllerSession::spawn(controller(&data)), health());
        assert_eq!(first.unwrap()["status"], 200);

        let session = supervisor.session.lock().unwrap().clone().unwrap();
        let child = Arc::clone(session.child.as_ref().unwrap());

        let retiring = {
            let supervisor = Arc::clone(&supervisor);
            thread::spawn(move || supervisor.retire(&session))
        };

        loop {
            let slot = supervisor.session.lock().unwrap();
            if slot.is_none() {
                assert!(exited(&child), "the slot freed with the controller alive");
                break;
            }
        }

        assert_eq!(retiring.join().unwrap(), None);

        let next =
            supervisor.request_with(|| ControllerSession::spawn(controller(&data)), health());
        assert_eq!(next.unwrap()["status"], 200);
    }

    #[test]
    fn refuses_a_second_writer() {
        let data = ScratchDir::new("writer");
        let session = ControllerSession::spawn(controller(&data)).unwrap();

        assert_eq!(call(&session, "GET", "/health", Value::Null)["status"], 200);

        let mut second = controller(&data)
            .arg(DESKTOP_FLAG)
            .stdin(Stdio::piped())
            .stdout(Stdio::null())
            .stderr(Stdio::null())
            .spawn()
            .unwrap();

        let deadline = Instant::now() + Duration::from_secs(10);

        let status = loop {
            if let Some(status) = second.try_wait().unwrap() {
                break status;
            }

            assert!(
                Instant::now() < deadline,
                "the second controller kept running"
            );
            thread::sleep(Duration::from_millis(50));
        };

        assert!(!status.success());
    }

    #[test]
    fn navigation_stays_on_the_app_origin() {
        let url = |value: &str| Url::parse(value).unwrap();
        let app = if cfg!(windows) {
            [
                "http://tauri.localhost/",
                "https://tauri.localhost/endpoints?x=1",
            ]
        } else {
            ["tauri://localhost/", "tauri://localhost/endpoints?x=1"]
        };
        for allowed in app {
            assert!(allows_navigation(&url(allowed), None), "{allowed}");
        }
        let dev = url("http://127.0.0.1:5173");
        assert!(allows_navigation(
            &url("http://127.0.0.1:5173/topology"),
            Some(&dev)
        ));
        for refused in [
            "https://example.com/",
            "http://127.0.0.1:5173/",
            "tauri://localhost.example.com/",
            "tauri://localhost:8080/",
            "http://tauri.localhost.example.com/",
            "http://tauri.localhost:8080/",
            "https://localhost/",
            "file:///etc/passwd",
            "data:text/html,x",
            "about:blank",
        ] {
            assert!(!allows_navigation(&url(refused), None), "{refused}");
        }
        for refused in [
            "http://127.0.0.1:5174/",
            "https://127.0.0.1:5173/",
            "http://localhost:5173/",
        ] {
            assert!(!allows_navigation(&url(refused), Some(&dev)), "{refused}");
        }
    }

    #[test]
    fn refuses_oversized_requests() {
        let data = ScratchDir::new("oversized");
        let session = ControllerSession::spawn(controller(&data)).unwrap();

        let result = session.request(
            DesktopRequest {
                method: "POST".into(),
                path: "/profiles".into(),
                body: json!({ "name": "x".repeat(MAX_REQUEST) }),
            },
            Instant::now() + REQUEST_TIMEOUT,
        );

        assert_eq!(result.unwrap_err(), "Request too large");
    }

    fn exited(child: &Arc<Mutex<Child>>) -> bool {
        child.lock().unwrap().try_wait().unwrap().is_some()
    }

    #[test]
    fn leaves_no_controller_behind() {
        let data = ScratchDir::new("exit");
        let session = ControllerSession::spawn(controller(&data)).unwrap();
        let child = Arc::clone(session.child.as_ref().unwrap());

        drop(session);

        assert!(exited(&child), "the controller outlived its session");
    }

    #[test]
    fn shutdown_does_not_wait_for_a_request() {
        let data = ScratchDir::new("shutdown-busy");
        let supervisor = Arc::new(ControllerSupervisor::default());
        let busy = Arc::clone(&supervisor);
        let fakes = Arc::new(Mutex::new(Vec::new()));
        let started = Arc::clone(&fakes);

        // A real process that is never answered: the request goes to the fake's pipes.
        let mut idle = controller(&data);
        idle.arg(DESKTOP_FLAG)
            .stdin(Stdio::piped())
            .stdout(Stdio::null());

        let request = thread::spawn(move || {
            busy.request_with(
                || {
                    let (session, fake) = Fake::with(Some(idle.spawn().unwrap()));
                    started.lock().unwrap().push(fake);
                    Ok(session)
                },
                health(),
            )
        });

        loop {
            if let Some(fake) = fakes.lock().unwrap().first() {
                fake.next();
                break;
            }
            thread::sleep(Duration::from_millis(10));
        }

        let child = Arc::clone(
            supervisor
                .session
                .lock()
                .unwrap()
                .as_ref()
                .unwrap()
                .child
                .as_ref()
                .unwrap(),
        );

        let started = Instant::now();
        supervisor.shutdown();

        assert!(
            started.elapsed() < Duration::from_secs(3),
            "shutdown waited for the request"
        );
        assert!(exited(&child));
        assert_eq!(request.join().unwrap().unwrap_err(), CONTROLLER_STOPPED);
        assert!(supervisor.session.lock().unwrap().is_none());
        assert_eq!(
            supervisor.request_with(|| Err("started".into()), health()),
            Err(SHUTTING_DOWN.into())
        );
    }

    #[test]
    fn shutdown_during_start_sends_nothing() {
        let data = ScratchDir::new("shutdown-start");
        let supervisor = ControllerSupervisor::default();
        let child = Mutex::new(None);

        let result = supervisor.request_with(
            || {
                let session = ControllerSession::spawn(controller(&data))?;
                *child.lock().unwrap() = session.child.clone();
                supervisor.closing.store(true, Ordering::Release);
                Ok(session)
            },
            DesktopRequest::new("POST", "/profiles", json!({ "name": "Closing" })),
        );

        assert_eq!(result.unwrap_err(), SHUTTING_DOWN);
        assert!(supervisor.session.lock().unwrap().is_none());
        assert!(exited(child.lock().unwrap().as_ref().unwrap()));
        assert!(
            !data.0.join("state.json").exists()
                || !fs::read_to_string(data.0.join("state.json"))
                    .unwrap()
                    .contains("Closing")
        );
    }

    #[test]
    fn expired_requests_are_not_sent() {
        let supervisor = Arc::new(ControllerSupervisor {
            timeout: Duration::from_millis(300),
            ..ControllerSupervisor::default()
        });

        let held = supervisor.session.lock().unwrap();
        let queued = Arc::clone(&supervisor);
        let starts = Arc::new(Mutex::new(0));
        let counted = Arc::clone(&starts);

        let request = thread::spawn(move || {
            queued.request_with(
                || {
                    *counted.lock().unwrap() += 1;
                    Err("started".into())
                },
                health(),
            )
        });

        thread::sleep(Duration::from_millis(500));
        drop(held);

        let result = request.join().unwrap();

        assert!(result.unwrap_err().contains("expired"));
        assert_eq!(*starts.lock().unwrap(), 0);
    }

    #[test]
    fn expired_after_start_is_not_sent() {
        let data = ScratchDir::new("late");
        let supervisor = ControllerSupervisor {
            timeout: Duration::from_millis(300),
            ..ControllerSupervisor::default()
        };

        let result = supervisor.request_with(
            || {
                thread::sleep(Duration::from_millis(400));
                ControllerSession::spawn(controller(&data))
            },
            DesktopRequest {
                method: "POST".into(),
                path: "/profiles".into(),
                body: json!({ "name": "Late" }),
            },
        );

        assert!(result.unwrap_err().contains("expired"));
        assert!(
            !data.0.join("state.json").exists()
                || !fs::read_to_string(data.0.join("state.json"))
                    .unwrap()
                    .contains("Late")
        );
    }

    #[test]
    fn reports_a_controller_already_running() {
        let data = ScratchDir::new("held");
        let first = ControllerSession::spawn(controller(&data)).unwrap();
        assert_eq!(call(&first, "GET", "/health", Value::Null)["status"], 200);

        let supervisor = ControllerSupervisor::default();
        let result =
            supervisor.request_with(|| ControllerSession::spawn(controller(&data)), health());

        assert!(result
            .unwrap_err()
            .starts_with("Another EgressLab controller is using this data directory"));
        assert!(supervisor.session.lock().unwrap().is_none());
    }

    #[test]
    fn oversized_requests_keep_the_controller() {
        let data = ScratchDir::new("oversized-kept");
        let supervisor = ControllerSupervisor::default();

        let first =
            supervisor.request_with(|| ControllerSession::spawn(controller(&data)), health());
        assert_eq!(first.unwrap()["status"], 200);

        let oversized = supervisor.request_with(
            || Err("restarted".into()),
            DesktopRequest {
                method: "POST".into(),
                path: "/profiles".into(),
                body: json!({ "name": "x".repeat(MAX_REQUEST) }),
            },
        );
        assert_eq!(oversized.unwrap_err(), "Request too large");

        let again = supervisor.request_with(|| Err("restarted".into()), health());
        assert_eq!(again.unwrap()["status"], 200);
    }

    // An expired request keeps the controller, which never saw it.
    #[test]
    fn expired_requests_keep_the_controller() {
        let data = ScratchDir::new("expired-kept");
        let session = ControllerSession::spawn(controller(&data)).unwrap();

        let result = session.request(
            DesktopRequest {
                method: "POST".into(),
                path: "/profiles".into(),
                body: json!({ "name": "Expired" }),
            },
            Instant::now(),
        );
        assert_eq!(result.unwrap_err(), REQUEST_EXPIRED);

        thread::sleep(Duration::from_millis(200));
        assert!(!exited(session.child.as_ref().unwrap()));

        let profiles = call(&session, "GET", "/profiles", Value::Null);
        assert_eq!(profiles["body"]["items"], json!([]));
    }
}
