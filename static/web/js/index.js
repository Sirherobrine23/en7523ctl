const $ = (id) => document.getElementById(id);
let ws = null,
	currentPort = "",
	wsGeneration = 0;
const encoder = new TextEncoder();
const terminal = new Terminal({
	cursorBlink: true,
	convertEol: true,
	scrollback: 10000,
	fontFamily: "ui-monospace, SFMono-Regular, Menlo, Consolas, monospace",
	fontSize: 14,
	theme: {
		background: "#05080c",
		foreground: "#d6e2ef",
		cursor: "#edf2f7",
		selectionBackground: "#344153",
	},
});
const fitAddon = new FitAddon.FitAddon();
terminal.loadAddon(fitAddon);
terminal.open($("term"));
let fitFrame = 0;
function fitTerminal() {
	cancelAnimationFrame(fitFrame);
	fitFrame = requestAnimationFrame(() => {
		if ($("term").clientWidth && $("term").clientHeight) fitAddon.fit();
	});
}
const terminalResize = new ResizeObserver(fitTerminal);
terminalResize.observe($("term"));
document.fonts.ready.then(fitTerminal);
fitTerminal();
function token() {
	return $("token").value.trim();
}
function authHeaders(extra = {}) {
	const h = { ...extra };
	if (token()) h.Authorization = "Bearer " + token();
	return h;
}
async function api(url, opt = {}) {
	opt.headers = authHeaders(opt.headers || {});
	const r = await fetch(url, opt);
	if (!r.ok) {
		let m = await r.text();
		try {
			m = JSON.parse(m).error || m;
		} catch {}
		throw new Error(m);
	}
	return r;
}
function appendBytes(bytes) {
	terminal.write(bytes);
}
function setStatus(t, cls = "") {
	$("status").textContent = t;
	$("status").className = "status " + cls;
}
function wsURL(port) {
	const proto = location.protocol === "https:" ? "wss:" : "ws:";
	const q = new URLSearchParams();
	if (token()) q.set("token", token());
	return `${proto}//${location.host}/api/ports/${encodeURIComponent(port)}/ws${q.size ? "?" + q.toString() : ""}`;
}
function disconnectWS() {
	wsGeneration++;
	if (ws) {
		try {
			ws.close(1000, "switching port");
		} catch {}
		ws = null;
	}
}
function connectWS() {
	const port = $("port").value;
	if (!port) return;
	if (ws && currentPort === port && ws.readyState <= 1) return;
	disconnectWS();
	currentPort = port;
	// Each connection receives a fresh UART snapshot from the server.
	terminal.reset();
	const generation = wsGeneration;
	const sock = new WebSocket(wsURL(port));
	ws = sock;
	sock.binaryType = "arraybuffer";
	sock.onopen = () => {
		if (generation !== wsGeneration) return;
		setStatus("WebSocket connected · shared write", "good");
	};
	sock.onmessage = (e) => {
		if (generation !== wsGeneration) return;
		if (typeof e.data === "string") {
			try {
				const j = JSON.parse(e.data);
				if (j.type === "write_error") {
					setStatus(j.error, j.transfer_active ? "warn" : "bad");
				} else if (j.type === "ready") {
					setStatus(
						j.transfer_active
							? "WebSocket connected · transfer locked"
							: "WebSocket connected · shared write",
						j.transfer_active ? "warn" : "good",
					);
				}
			} catch {}
			return;
		}
		if (e.data instanceof ArrayBuffer) appendBytes(new Uint8Array(e.data));
		else if (e.data instanceof Blob)
			e.data.arrayBuffer().then((b) => {
				if (generation === wsGeneration) appendBytes(new Uint8Array(b));
			});
	};
	sock.onclose = () => {
		if (generation !== wsGeneration) return;
		setStatus("WebSocket disconnected", "bad");
		ws = null;
		setTimeout(() => {
			if (generation === wsGeneration) connectWS();
		}, 1000);
	};
	sock.onerror = () => {
		if (generation === wsGeneration) setStatus("WebSocket error", "bad");
	};
}
function write(data) {
	if (!ws || ws.readyState !== WebSocket.OPEN)
		throw new Error("WebSocket is not connected");
	ws.send(data);
}
function lineEnding() {
	const v = $("lineEnding").value;
	return v === "cr" ? "\r" : v === "lf" ? "\n" : v === "crlf" ? "\r\n" : "";
}
function sendLine(appendEnding = true) {
	try {
		let t = $("input").value;
		if (appendEnding) t += lineEnding();
		write(encoder.encode(t));
		$("input").value = "";
	} catch (e) {
		setStatus(e.message, "bad");
	}
}
async function refresh() {
	try {
		const r = await api("/api/ports");
		const j = await r.json();
		const old = $("port").value;
		$("port").innerHTML = "";
		for (const p of j.ports) {
			const o = document.createElement("option");
			o.value = p.Name;
			o.textContent =
				p.Name +
				" · " +
				(p.Connected ? "connected" : "disconnected") +
				" · " +
				(p.ReadOnly ? "ro" : "rw");
			$("port").appendChild(o);
		}
		if (old && [...$("port").options].some((x) => x.value === old))
			$("port").value = old;
		const p = j.ports.find((x) => x.Name === $("port").value);
		if (p) updateStatus(p);
		connectWS();
	} catch (e) {
		setStatus(e.message, "bad");
	}
}
function updateStatus(p) {
	if (!p) return;
	const lock = p.TransferActive ? "transfer locked" : "shared write";
	setStatus(
		`${p.Connected ? "connected" : "disconnected"} · ${p.Baud} baud · ${p.Device} · ${lock}`,
		p.Connected ? (p.TransferActive ? "warn" : "good") : "bad",
	);
}
async function sendFile() {
	try {
		const f = $("sendFile").files[0];
		if (!f) throw new Error("select a file");
		const port = $("port").value;
		const proto = $("sendProto").value;
		const name = $("remoteName").value || f.name;
		const url = `/api/ports/${encodeURIComponent(port)}/transfer/send?protocol=${proto}&one_k=${$("xmode").value}&filename=${encodeURIComponent(name)}`;
		$("sendState").textContent = "locking UART and transferring…";
		$("sendProgress").style.width = "0";
		const r = await api(url, {
			method: "POST",
			body: f,
			headers: { "Content-Type": "application/octet-stream" },
		});
		const reader = r.body.getReader();
		const td = new TextDecoder();
		let buf = "";
		for (;;) {
			const { value, done } = await reader.read();
			if (done) break;
			buf += td.decode(value, { stream: true });
			let i;
			while ((i = buf.indexOf("\n")) >= 0) {
				const line = buf.slice(0, i);
				buf = buf.slice(i + 1);
				if (!line) continue;
				const j = JSON.parse(line);
				if (j.type === "progress") {
					const pct = j.total ? Math.min(100, (j.bytes * 100) / j.total) : 0;
					$("sendProgress").style.width = pct + "%";
					$("sendState").textContent =
						`${j.bytes}/${j.total} bytes (${pct.toFixed(1)}%)`;
				} else if (j.type === "error") throw new Error(j.error);
				else if (j.type === "done") {
					$("sendProgress").style.width = "100%";
					$("sendState").textContent = `done: ${j.bytes} bytes`;
				}
			}
		}
	} catch (e) {
		$("sendState").textContent = e.message;
	} finally {
		refresh();
	}
}
async function recvFile() {
	try {
		const port = $("port").value;
		const proto = $("recvProto").value;
		$("recvState").textContent = "UART locked; waiting for transfer…";
		const r = await api(
			`/api/ports/${encodeURIComponent(port)}/transfer/receive?protocol=${proto}`,
			{ method: "POST" },
		);
		const blob = await r.blob();
		let name = r.headers.get("X-Transfer-Filename") || `${proto}-receive.bin`;
		const a = document.createElement("a");
		a.href = URL.createObjectURL(blob);
		a.download = name;
		a.click();
		setTimeout(() => URL.revokeObjectURL(a.href), 2000);
		$("recvState").textContent = `received ${blob.size} bytes as ${name}`;
	} catch (e) {
		$("recvState").textContent = e.message;
	} finally {
		refresh();
	}
}
function writeTerminal(data) {
	if (!$("rawKeys").checked) return;
	try {
		write(data);
	} catch (err) {
		setStatus(err.message, "bad");
	}
}
terminal.onData((data) => writeTerminal(encoder.encode(data)));
terminal.onBinary((data) =>
	writeTerminal(Uint8Array.from(data, (c) => c.charCodeAt(0) & 255)),
);
$("rawKeys").onchange = () => {
	terminal.options.disableStdin = !$("rawKeys").checked;
};
terminal.options.disableStdin = !$("rawKeys").checked;
$("refresh").onclick = refresh;
$("port").onchange = () => {
	currentPort = "";
	disconnectWS();
	connectWS();
	refresh();
};
$("send").onclick = () => sendLine(true);
$("clear").onclick = () => terminal.reset();
$("sendFileBtn").onclick = sendFile;
$("recvBtn").onclick = recvFile;
$("token").onchange = () => {
	currentPort = "";
	disconnectWS();
	refresh();
};
$("input").addEventListener("keydown", (e) => {
	if (e.ctrlKey && e.key === "Enter") {
		e.preventDefault();
		sendLine(false);
	}
});
window.addEventListener("beforeunload", disconnectWS);
refresh();
setInterval(refresh, 5000);
