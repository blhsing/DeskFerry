import json
import asyncio
import struct

from fastapi.testclient import TestClient
from starlette.requests import Request
from starlette.websockets import WebSocketState

from app import (
    AgentIdentity,
    HTTP_STREAM_ACK,
    HTTP_STREAM_BINARY,
    HTTP_STREAM_CLOSE,
    HTTP_STREAM_TEXT,
    HTTPStreamFrame,
    HTTPStreamWebSocket,
    RELAY_VERSION,
    RelayHub,
    app,
    is_known_service,
    room_id,
)


class FakeWebSocket:
    def __init__(self, fail_text: bool = False, label: str = "", control_order=None):
        self.client_state = WebSocketState.CONNECTED
        self.application_state = WebSocketState.CONNECTED
        self.fail_text = fail_text
        self.text_messages = []
        self.json_messages = []
        self.byte_messages = []
        self.closed = False
        self.close_code = None
        self.close_reason = ""
        self._received = asyncio.Queue()
        self.label = label
        self.control_order = control_order

    async def send_text(self, text):
        if self.fail_text:
            raise RuntimeError("stale websocket")
        self.text_messages.append(text)
        if self.control_order is not None:
            self.control_order.append(self.label)

    async def send_bytes(self, payload):
        self.byte_messages.append(payload)

    async def send_json(self, payload):
        self.json_messages.append(payload)

    async def receive(self):
        return await self._received.get()

    async def receive_json(self):
        return await self._received.get()

    async def close(self, code=1000, reason=""):
        self.closed = True
        self.close_code = code
        self.close_reason = reason
        self.client_state = WebSocketState.DISCONNECTED
        self.application_state = WebSocketState.DISCONNECTED
        self._received.put_nowait(
            {"type": "websocket.disconnect", "code": code, "reason": reason}
        )


def test_room_id_matches_dotnet_normalization():
    assert room_id("") == "default"
    assert room_id(" WorkDesk ") == "workdesk"
    assert room_id("/Team Room!!/") == "team-room"
    assert room_id("...") == "default"
    assert room_id("A" * 80) == "a" * 64


def test_health_and_empty_status():
    client = TestClient(app)

    health = client.get("/relay/health")
    assert health.status_code == 200
    assert health.json()["service"] == "DeskFerry.Relay"
    assert health.json()["version"] == RELAY_VERSION

    dashboard = client.get("/relay/")
    assert dashboard.status_code == 200
    assert f"v{RELAY_VERSION}" in dashboard.text

    status = client.get("/relay/status?room=unit-empty")
    assert status.status_code == 200
    body = status.json()
    assert body["service"] == "DeskFerry.Relay"
    assert body["rooms"] == []


def test_icon_endpoint():
    client = TestClient(app)

    response = client.get("/relay/icon.svg")
    assert response.status_code == 200
    assert response.headers["content-type"].startswith("image/svg+xml")
    assert "<svg" in response.text


def test_http_stream_sequence_ack_and_duplicate_suppression():
    async def scenario():
        request = Request({
            "type": "http",
            "method": "GET",
            "path": "/relay/unit/stream/id/down",
            "headers": [],
            "query_string": b"",
            "client": ("127.0.0.1", 12345),
            "server": ("127.0.0.1", 80),
            "scheme": "http",
        })
        stream = HTTPStreamWebSocket(request, "s" * 32)
        await stream.apply(HTTPStreamFrame(HTTP_STREAM_TEXT, 1, b"one"))
        await stream.apply(HTTPStreamFrame(HTTP_STREAM_TEXT, 1, b"one"))
        assert await stream.receive_text() == "one"
        assert stream.incoming.empty()

        await stream.send_bytes(b"two")
        frames, ack = await stream.snapshot(0)
        assert ack == 1
        assert [(frame.kind, frame.sequence, frame.payload) for frame in frames] == [
            (HTTP_STREAM_BINARY, 1, b"two")
        ]
        await stream.apply(HTTPStreamFrame(HTTP_STREAM_ACK, 1))
        frames, _ = await stream.snapshot(0)
        assert frames == []

    asyncio.run(scenario())


def test_http_stream_restart_closes_at_client_expected_sequence():
    async def scenario():
        request = Request({
            "type": "http",
            "method": "GET",
            "path": "/relay/unit/stream/id/down",
            "headers": [],
            "query_string": b"",
            "client": ("127.0.0.1", 12345),
            "server": ("127.0.0.1", 80),
            "scheme": "http",
        })
        stream = HTTPStreamWebSocket(request, "s" * 32)
        assert await stream.apply(HTTPStreamFrame(HTTP_STREAM_ACK, 9)) is True
        await stream.close(1013, "HTTP stream state lost; reconnect")
        frames, _ = await stream.snapshot(0)
        assert [(frame.kind, frame.sequence) for frame in frames] == [(HTTP_STREAM_CLOSE, 10)]

    asyncio.run(scenario())


def test_http_stream_batch_applies_get_ack_and_answers_ack_advance():
    def download_request(ack: int) -> Request:
        async def receive():
            return {"type": "http.request", "body": b"", "more_body": False}

        return Request({
            "type": "http",
            "method": "GET",
            "path": "/relay/unit/stream/id/down",
            "headers": [(b"x-deskferry-stream-ack", str(ack).encode())],
            "query_string": b"",
            "client": ("127.0.0.1", 12345),
            "server": ("127.0.0.1", 80),
            "scheme": "http",
        }, receive)

    def records(body: bytes) -> list[tuple[int, int]]:
        result = []
        while body:
            kind, sequence, length = struct.unpack(">BQI", body[:13])
            result.append((kind, sequence))
            body = body[13 + length:]
        return result

    async def scenario():
        stream = HTTPStreamWebSocket(download_request(0), "s" * 32)
        stream.down_batch = True
        stream.down_primed = True
        await stream.send_bytes(b"one")
        await stream.send_bytes(b"two")

        response = await stream.serve_download(download_request(1))
        assert response.headers["x-deskferry-stream-ack"] == "1"
        assert records(response.body) == [(HTTP_STREAM_ACK, 0), (HTTP_STREAM_BINARY, 2)]

        # Once the client has everything, a parked batch answers as soon as the
        # relay's own receive acknowledgement advances.
        download = asyncio.create_task(stream.serve_download(download_request(2)))
        await asyncio.sleep(0.05)
        assert not download.done()
        await stream.apply(HTTPStreamFrame(HTTP_STREAM_TEXT, 1, b"up"))
        response = await asyncio.wait_for(download, timeout=1)
        assert records(response.body) == [(HTTP_STREAM_ACK, 1)]

    asyncio.run(scenario())


def test_http_stream_reorders_pipelined_records():
    async def scenario():
        request = Request({
            "type": "http",
            "method": "POST",
            "path": "/relay/unit/stream/id/up",
            "headers": [],
            "query_string": b"",
            "client": ("127.0.0.1", 12345),
            "server": ("127.0.0.1", 80),
            "scheme": "http",
        })
        stream = HTTPStreamWebSocket(request, "s" * 32)
        for sequence in (3, 2, 3, 1, 4):
            await stream.apply(HTTPStreamFrame(HTTP_STREAM_TEXT, sequence, str(sequence).encode()))
        assert [await stream.receive_text() for _ in range(4)] == ["1", "2", "3", "4"]
        assert stream.incoming.empty()
        assert stream.receive_ahead == {} and stream.receive_ahead_bytes == 0

    asyncio.run(scenario())


def test_http_stream_pipelined_downloads_split_and_resend(monkeypatch):
    import app as relay_app

    def download_request(ack: int) -> Request:
        async def receive():
            return {"type": "http.request", "body": b"", "more_body": False}

        return Request({
            "type": "http",
            "method": "GET",
            "path": "/relay/unit/stream/id/down",
            "headers": [
                (b"x-deskferry-stream-ack", str(ack).encode()),
                (b"x-deskferry-stream-pipeline", b"1"),
            ],
            "query_string": b"",
            "client": ("127.0.0.1", 12345),
            "server": ("127.0.0.1", 80),
            "scheme": "http",
        }, receive)

    def data_sequences(body: bytes) -> list[int]:
        result = []
        while body:
            kind, sequence, length = struct.unpack(">BQI", body[:13])
            if kind != HTTP_STREAM_ACK:
                result.append(sequence)
            body = body[13 + length:]
        return result

    async def scenario():
        stream = HTTPStreamWebSocket(download_request(0), "s" * 32)
        stream.down_batch = True
        stream.down_primed = True

        # Two GETs wait together; each new record goes to exactly one of them.
        first = asyncio.create_task(stream.serve_download(download_request(0)))
        second = asyncio.create_task(stream.serve_download(download_request(0)))
        await asyncio.sleep(0.05)
        await stream.send_bytes(b"one")
        done, pending = await asyncio.wait({first, second}, timeout=1, return_when=asyncio.FIRST_COMPLETED)
        response = done.pop().result()
        assert response.headers["x-deskferry-stream-pipeline"] == "1"
        assert data_sequences(response.body) == [1]
        waiting = pending.pop()
        await stream.send_bytes(b"two")
        response = await asyncio.wait_for(waiting, timeout=1)
        assert data_sequences(response.body) == [2]

        # Neither response was acknowledged: once the resend delay passes, the
        # next GET carries both again from the client's acknowledged point.
        monkeypatch.setattr(relay_app, "HTTP_STREAM_RESEND_AFTER", 0.1)
        await asyncio.sleep(0.15)
        response = await asyncio.wait_for(stream.serve_download(download_request(0)), timeout=1)
        assert data_sequences(response.body) == [1, 2]

    asyncio.run(scenario())


def test_home_agent_status_presence():
    client = TestClient(app)
    headers = {"X-DeskFerry-Role": "home-agent"}

    with client.websocket_connect("/relay/unit-home/ws", headers=headers):
        status = client.get("/relay/status?room=unit-home").json()
        assert status["rooms"][0]["home_agent_connected"] is True

    status = client.get("/relay/status?room=unit-home").json()
    assert status["rooms"][0]["home_agent_connected"] is False


def test_diagnostic_log_batch_is_acknowledged():
    client = TestClient(app)
    headers = {
        "X-DeskFerry-Role": "diagnostic-log",
        "X-DeskFerry-Log-Component": "home-agent-test",
        "X-DeskFerry-Log-Instance": "unit",
    }
    with client.websocket_connect("/relay/unit-logs/ws", headers=headers) as logs:
        logs.send_json({"entries": ["queued before connect", "connected"]})
        assert logs.receive_json() == {"accepted": 2}


def test_legacy_role_header_is_still_accepted():
    client = TestClient(app)
    headers = {"X-TunnelDesktop-Role": "probe"}

    with client.websocket_connect("/relay/unit-legacy/ws", headers=headers):
        pass


def test_agent_client_pair_and_bridge_bytes():
    agent_headers = {"X-DeskFerry-Role": "agent"}
    client_headers = {"X-DeskFerry-Role": "client"}

    # Entering the TestClient context shares one event loop across both
    # WebSockets. Without it, each websocket_connect gets its own portal thread
    # and loop, so the client handler resolves the agent's asyncio pairing
    # future from a foreign thread and the agent loop may never wake.
    with TestClient(app) as client, client.websocket_connect("/relay/unit-bridge/ws", headers=agent_headers) as agent:
        with client.websocket_connect("/relay/unit-bridge/ws", headers=client_headers) as home:
            assert agent.receive_text() == "start"
            assert home.receive_text() == "start"

            home.send_bytes(b"from-home")
            assert agent.receive_bytes() == b"from-home"

            agent.send_bytes(b"from-agent")
            assert home.receive_bytes() == b"from-agent"

            status = client.get("/relay/status?room=unit-bridge").json()
            assert status["rooms"][0]["active_pairs"] == 1
            assert status["rooms"][0]["total_pairs"] == 1


def test_resumable_pair_coordinates_both_sides_after_drop():
    from app import RelayRoom, ResumeSession

    async def scenario():
        room = RelayRoom("unit-resume")
        removed = []
        session = ResumeSession("0" * 32, room, "work", "home", removed.append)
        agent = FakeWebSocket()
        home = FakeWebSocket()
        client_done = asyncio.Future()
        session_task = asyncio.create_task(session.run(agent, home, client_done, lambda: None))

        await home._received.put({"type": "websocket.receive", "bytes": b"before-drop"})
        for _ in range(50):
            if agent.byte_messages:
                break
            await asyncio.sleep(0.01)
        assert agent.byte_messages == [b"before-drop"]

        # Some proxies terminate a transport with a normal close code but no
        # DeskFerry logical-close marker. The logical session must still resume.
        await home._received.put({"type": "websocket.disconnect", "code": 1000, "reason": ""})
        for _ in range(50):
            if agent.closed:
                break
            await asyncio.sleep(0.01)
        assert agent.closed is True

        resumed_agent = FakeWebSocket()
        resumed_home = FakeWebSocket()
        agent_attach = asyncio.create_task(session.attach("agent", resumed_agent, "work-2"))
        home_attach = asyncio.create_task(session.attach("client", resumed_home, "home-2"))
        for _ in range(50):
            if resumed_agent.text_messages and resumed_home.text_messages:
                break
            await asyncio.sleep(0.01)
        assert resumed_agent.text_messages == ["resume " + session.id]
        assert resumed_home.text_messages == ["resume " + session.id]

        await resumed_agent._received.put({"type": "websocket.receive", "bytes": b"after-resume"})
        for _ in range(50):
            if resumed_home.byte_messages:
                break
            await asyncio.sleep(0.01)
        assert resumed_home.byte_messages == [b"after-resume"]

        await resumed_home._received.put({"type": "websocket.receive", "bytes": b"reverse-after-resume"})
        for _ in range(50):
            if resumed_agent.byte_messages[-1:] == [b"reverse-after-resume"]:
                break
            await asyncio.sleep(0.01)
        assert resumed_agent.byte_messages[-1:] == [b"reverse-after-resume"]

        await resumed_home._received.put({"type": "websocket.disconnect", "code": 1000, "reason": "session closed"})
        await asyncio.wait_for(session_task, timeout=2)
        await asyncio.gather(agent_attach, home_attach)
        status = await room.snapshot()
        assert status["active_pairs"] == 0
        assert status["total_pairs"] == 1
        assert removed == [session]

    asyncio.run(scenario())


def test_resume_attachment_interrupts_silently_abandoned_transport():
    from app import RelayRoom, ResumeSession

    async def scenario():
        room = RelayRoom("unit-abandon")
        session = ResumeSession("e" * 32, room, "work", "home", lambda _: None)
        agent = FakeWebSocket()
        home = FakeWebSocket()
        session_task = asyncio.create_task(session.run(agent, home, asyncio.Future(), lambda: None))

        # The agent gives up on a stalled transport without closing it, as an
        # HTTP-stream transport does, and attaches a resume socket. The relay
        # must not wait for the abandoned transport to expire.
        resumed_agent = FakeWebSocket()
        agent_attach = asyncio.create_task(session.attach("agent", resumed_agent, "work-2"))
        for _ in range(50):
            if home.closed:
                break
            await asyncio.sleep(0.01)
        assert home.closed is True

        resumed_home = FakeWebSocket()
        home_attach = asyncio.create_task(session.attach("client", resumed_home, "home-2"))
        for _ in range(50):
            if resumed_agent.text_messages and resumed_home.text_messages:
                break
            await asyncio.sleep(0.01)
        assert resumed_agent.text_messages == ["resume " + session.id]
        assert resumed_home.text_messages == ["resume " + session.id]

        session_task.cancel()
        for task in (agent_attach, home_attach):
            task.cancel()
        await asyncio.gather(session_task, agent_attach, home_attach, return_exceptions=True)

    asyncio.run(scenario())


def test_resume_ignores_attachment_closed_before_its_peer_arrived():
    from app import ReadAheadWebSocket, RelayRoom, ResumeSession

    async def scenario():
        room = RelayRoom("unit-abandoned")
        session = ResumeSession("f" * 32, room, "work", "home", lambda _: None)
        recovered = asyncio.create_task(session.run_recovered(lambda: None))

        # The agent attaches, then abandons this socket to try another relay.
        abandoned = FakeWebSocket()
        abandoned_attach = asyncio.create_task(session.attach("agent", ReadAheadWebSocket(abandoned), "work-1"))
        await abandoned._received.put({"type": "websocket.disconnect", "code": 1000, "reason": ""})
        await asyncio.sleep(0.02)

        home = FakeWebSocket()
        home_attach = asyncio.create_task(session.attach("client", ReadAheadWebSocket(home), "home-1"))
        await asyncio.sleep(0.02)
        agent = FakeWebSocket()
        agent_attach = asyncio.create_task(session.attach("agent", ReadAheadWebSocket(agent), "work-2"))
        for _ in range(50):
            if agent.text_messages and home.text_messages:
                break
            await asyncio.sleep(0.01)
        assert abandoned.text_messages == []
        assert agent.text_messages == ["resume " + session.id]
        assert home.text_messages == ["resume " + session.id]

        recovered.cancel()
        for task in (abandoned_attach, home_attach, agent_attach):
            task.cancel()
        await asyncio.gather(recovered, abandoned_attach, home_attach, agent_attach, return_exceptions=True)

    asyncio.run(scenario())


def test_resumable_pair_coalesces_overlapping_side_replacements():
    from app import RelayRoom, ResumeSession

    async def scenario():
        room = RelayRoom("unit-overlap")
        session = ResumeSession("d" * 32, room, "work-1", "home-1", lambda _: None)
        agent = FakeWebSocket()
        home = FakeWebSocket()
        session_task = asyncio.create_task(
            session.run(agent, home, asyncio.Future(), lambda: None)
        )

        # Once either side fails, the relay closes both transports and waits
        # for a coordinated pair. If one side connects more than once while
        # the opposite side is still absent, only its newest socket is used.
        await agent._received.put({"type": "websocket.disconnect", "code": 1006, "reason": ""})
        agent_two = FakeWebSocket()
        agent_two_task = asyncio.create_task(session.attach("agent", agent_two, "work-2"))
        await asyncio.sleep(0.02)
        control_order = []
        agent_three = FakeWebSocket(label="agent-3", control_order=control_order)
        agent_three_task = asyncio.create_task(session.attach("agent", agent_three, "work-3"))
        await asyncio.sleep(0.02)
        home_two = FakeWebSocket(label="home-2", control_order=control_order)
        home_two_task = asyncio.create_task(session.attach("client", home_two, "home-2"))

        for _ in range(50):
            if len(control_order) == 2:
                break
            await asyncio.sleep(0.01)
        assert control_order == ["agent-3", "home-2"]
        assert agent_two.closed is True

        await asyncio.sleep(0.05)
        await home_two._received.put({"type": "websocket.receive", "bytes": b"coalesced"})
        for _ in range(50):
            if agent_three.byte_messages:
                break
            await asyncio.sleep(0.01)
        assert agent_three.byte_messages == [b"coalesced"]

        await home_two._received.put(
            {"type": "websocket.disconnect", "code": 1000, "reason": "session closed"}
        )
        await asyncio.wait_for(session_task, timeout=2)
        await asyncio.gather(agent_two_task, agent_three_task, home_two_task)

    asyncio.run(scenario())


def test_resumable_pair_reconstructs_after_relay_restart():
    async def scenario():
        hub = RelayHub()
        session_id = "a" * 32
        proof = "p" * 43
        agent = FakeWebSocket()
        home = FakeWebSocket()
        early_home = FakeWebSocket()
        await hub.serve_resume("unit-restart", early_home, "home-early", session_id, "client", proof, "rdp")
        assert early_home.close_code == 1013
        assert early_home.close_reason == "resume room not ready"

        agent_task = asyncio.create_task(
            hub.serve_resume("unit-restart", agent, "work", session_id, "agent", proof, "rdp")
        )
        home_task = asyncio.create_task(
            hub.serve_resume("unit-restart", home, "home", session_id, "client", proof, "rdp")
        )
        for _ in range(50):
            if agent.text_messages and home.text_messages:
                break
            await asyncio.sleep(0.01)
        assert agent.text_messages == ["resume " + session_id]
        assert home.text_messages == ["resume " + session_id]

        await home._received.put({"type": "websocket.receive", "bytes": b"after-relay-restart"})
        for _ in range(50):
            if agent.byte_messages:
                break
            await asyncio.sleep(0.01)
        assert agent.byte_messages == [b"after-relay-restart"]

        await home._received.put({"type": "websocket.disconnect", "code": 1000, "reason": "session closed"})
        await asyncio.wait_for(asyncio.gather(agent_task, home_task), timeout=2)
        assert f"unit-restart/{session_id}" not in hub._sessions
        status = await hub.snapshot("unit-restart")
        assert status["rooms"][0]["active_pairs"] == 0
        assert status["rooms"][0]["total_pairs"] == 1

    asyncio.run(scenario())


def test_completed_resumable_session_is_not_reconstructed():
    async def scenario():
        hub = RelayHub()
        room = await hub._room_for("unit-completed")
        proof = "p" * 43
        assert await room.authorize_agent(proof)
        session_id = "c" * 32
        session = hub._new_resume_session(room, "work", "home", proof, "rdp", session_id)
        session.finish()

        home = FakeWebSocket()
        await hub.serve_resume("unit-completed", home, "home-2", session_id, "client", proof, "rdp")
        assert home.close_code == 1008
        assert home.close_reason == "unknown resumable session"
        assert f"unit-completed/{session_id}" not in hub._sessions

    asyncio.run(scenario())


def test_dashboard_websocket_receives_snapshot():
    client = TestClient(app)

    with client.websocket_connect("/relay/unit-dashboard/ws?role=dashboard") as dashboard:
        payload = json.loads(dashboard.receive_text())
        assert payload["service"] == "DeskFerry.Relay"
        assert payload["rooms"] == []


def test_client_skips_stale_waiting_agent():
    async def scenario():
        hub = RelayHub()
        stale_agent = FakeWebSocket(fail_text=True)
        live_agent = FakeWebSocket()
        home = FakeWebSocket()

        stale_task = asyncio.create_task(hub.serve_agent("unit-stale", stale_agent, "stale-work"))
        live_task = asyncio.create_task(hub.serve_agent("unit-stale", live_agent, "live-work"))
        await asyncio.sleep(0)

        client_task = asyncio.create_task(hub.serve_client("unit-stale", home, "home"))
        for _ in range(50):
            if home.text_messages:
                break
            await asyncio.sleep(0.01)

        assert stale_agent.closed is True
        assert stale_agent.text_messages == []
        assert live_agent.text_messages == ["start"]
        assert home.text_messages == ["start"]

        for task in (client_task, stale_task, live_task):
            task.cancel()
        await asyncio.gather(client_task, stale_task, live_task, return_exceptions=True)

    asyncio.run(scenario())


def test_agent_identity_replaces_existing_waiting_socket():
    async def scenario():
        hub = RelayHub()
        first = FakeWebSocket()
        second = FakeWebSocket()
        identity = AgentIdentity("unit-agent", "2")

        first_task = asyncio.create_task(hub.serve_agent("unit-replace", first, "work-1", identity))
        await asyncio.sleep(0)
        assert (await hub.snapshot("unit-replace"))["rooms"][0]["waiting_agents"] == 1

        second_task = asyncio.create_task(hub.serve_agent("unit-replace", second, "work-2", identity))
        for _ in range(50):
            status = await hub.snapshot("unit-replace")
            if status["rooms"][0]["waiting_agents"] == 1 and first.closed:
                break
            await asyncio.sleep(0.01)

        status = await hub.snapshot("unit-replace")
        assert status["rooms"][0]["waiting_agents"] == 1
        assert first.closed is True

        for task in (first_task, second_task):
            task.cancel()
        await asyncio.gather(first_task, second_task, return_exceptions=True)

    asyncio.run(scenario())


def test_room_password_rejects_wrong_client_proof():
    async def scenario():
        hub = RelayHub()
        agent = FakeWebSocket()
        wrong_home = FakeWebSocket()

        agent_task = asyncio.create_task(
            hub.serve_agent("unit-protected", agent, "work", proof="correct-proof")
        )
        await asyncio.sleep(0)
        await hub.serve_client("unit-protected", wrong_home, "home", proof="wrong-proof")

        assert wrong_home.closed is True
        assert wrong_home.close_code == 1008
        assert wrong_home.close_reason == "room authentication failed"
        snapshot = await hub.snapshot("unit-protected")
        assert snapshot["rooms"][0]["protected"] is True

        agent_task.cancel()
        await asyncio.gather(agent_task, return_exceptions=True)

    asyncio.run(scenario())


def test_service_channels_do_not_cross_pair():
    async def scenario():
        hub = RelayHub()
        agent = FakeWebSocket()
        rdp_home = FakeWebSocket()
        winrm_home = FakeWebSocket()

        agent_task = asyncio.create_task(
            hub.serve_agent("unit-services", agent, "work", proof="proof", service="winrm")
        )
        await asyncio.sleep(0)
        await hub.serve_client("unit-services", rdp_home, "rdp-home", proof="proof", service="rdp")
        assert rdp_home.close_code == 1013

        client_task = asyncio.create_task(
            hub.serve_client("unit-services", winrm_home, "winrm-home", proof="proof", service="winrm")
        )
        for _ in range(50):
            if winrm_home.text_messages:
                break
            await asyncio.sleep(0.01)
        assert agent.text_messages == ["start"]
        assert winrm_home.text_messages == ["start"]

        for task in (agent_task, client_task):
            task.cancel()
        await asyncio.gather(agent_task, client_task, return_exceptions=True)

    asyncio.run(scenario())


def test_smb_service_channel_pairs_only_smb():
    async def scenario():
        hub = RelayHub()
        agent = FakeWebSocket()
        winrm_home = FakeWebSocket()
        smb_home = FakeWebSocket()

        agent_task = asyncio.create_task(
            hub.serve_agent("unit-smb", agent, "work", proof="proof", service="smb")
        )
        await asyncio.sleep(0)
        await hub.serve_client("unit-smb", winrm_home, "winrm-home", proof="proof", service="winrm")
        assert winrm_home.close_code == 1013

        client_task = asyncio.create_task(
            hub.serve_client("unit-smb", smb_home, "smb-home", proof="proof", service="smb")
        )
        for _ in range(50):
            if smb_home.text_messages:
                break
            await asyncio.sleep(0.01)
        assert agent.text_messages == ["start"]
        assert smb_home.text_messages == ["start"]

        for task in (agent_task, client_task):
            task.cancel()
        await asyncio.gather(agent_task, client_task, return_exceptions=True)

    asyncio.run(scenario())


def test_v2_on_demand_pairing_and_busy_rejection():
    async def scenario():
        hub = RelayHub()
        control = FakeWebSocket()
        home = FakeWebSocket()
        agent = FakeWebSocket()
        control_task = asyncio.create_task(
            hub.serve_agent_control("unit-v2", control, "work", "unit-agent", {"screen"}, 1)
        )
        for _ in range(50):
            if control.json_messages:
                break
            await asyncio.sleep(0.01)
        assert control.json_messages[0]["type"] == "control-ready"
        assert control.json_messages[0]["protocol_version"] == 2
        assert control.json_messages[0]["heartbeat"] is True

        home_task = asyncio.create_task(
            hub.serve_v2_client("unit-v2", home, "home", True, "", "screen", heartbeat=True)
        )
        for _ in range(50):
            if len(control.json_messages) > 1:
                break
            await asyncio.sleep(0.01)
        offer = control.json_messages[1]
        assert offer["type"] == "session-offer"
        assert offer["service"] == "screen"
        assert offer["heartbeat"] is True
        await control._received.put({"type": "accept", "session_id": offer["session_id"], "heartbeat": True})
        agent_task = asyncio.create_task(
            hub.serve_agent_session(
                "unit-v2", agent, "work-data", "unit-agent",
                offer["session_id"], True, "", "screen",
            )
        )
        for _ in range(50):
            if home.json_messages and agent.json_messages:
                break
            await asyncio.sleep(0.01)
        assert home.json_messages[-1]["type"] == "session-ready"
        assert home.json_messages[-1]["service"] == "screen"
        assert home.json_messages[-1]["heartbeat"] is True
        assert agent.json_messages[-1]["session_id"] == offer["session_id"]
        assert agent.json_messages[-1]["service"] == "screen"
        assert agent.json_messages[-1]["heartbeat"] is True

        busy = FakeWebSocket()
        await hub.serve_v2_client("unit-v2", busy, "home-2", True, "", "screen")
        assert busy.json_messages[-1]["type"] == "busy"
        status = (await hub.snapshot("unit-v2"))["rooms"][0]
        assert status["control_connections"] == 1
        assert status["pending_requests"] == 0
        assert status["busy_rejections"] == 1

        await home._received.put({"type": "websocket.receive", "bytes": b"v2-data"})
        for _ in range(50):
            if agent.byte_messages:
                break
            await asyncio.sleep(0.01)
        assert agent.byte_messages == [b"v2-data"]

        for task in (home_task, agent_task, control_task):
            task.cancel()
        await asyncio.gather(home_task, agent_task, control_task, return_exceptions=True)

    asyncio.run(scenario())


def test_v2_control_heartbeat():
    async def scenario():
        hub = RelayHub()
        control = FakeWebSocket()
        control_task = asyncio.create_task(
            hub.serve_agent_control("unit-heartbeat", control, "work", "unit-agent", {"rdp"}, 1)
        )
        for _ in range(50):
            if control.json_messages:
                break
            await asyncio.sleep(0.01)
        assert control.json_messages[0]["type"] == "control-ready"
        assert control.json_messages[0]["protocol_version"] == 2
        assert control.json_messages[0]["heartbeat"] is True

        await control._received.put({"type": "control-ping"})
        for _ in range(50):
            if len(control.json_messages) > 1:
                break
            await asyncio.sleep(0.01)
        assert control.json_messages[1]["type"] == "control-pong"

        control_task.cancel()
        await asyncio.gather(control_task, return_exceptions=True)

    asyncio.run(scenario())


def test_resume_socket_queued_when_session_finishes_is_closed_terminally():
    from app import RelayRoom, ResumeSession

    async def scenario():
        room = RelayRoom("unit-finish-queued")
        session = ResumeSession("d" * 32, room, "work", "home", lambda _: None)
        home = FakeWebSocket()
        attach = asyncio.create_task(session.attach("client", home, "home-2"))
        await asyncio.sleep(0.05)
        session.finish()
        assert await asyncio.wait_for(attach, 2) is True
        assert home.close_code == 1008
        assert home.close_reason == "unknown resumable session"

    asyncio.run(scenario())


def test_v2_control_idle_timeout_after_heartbeat(monkeypatch):
    import app as relay_app

    monkeypatch.setattr(relay_app, "CONTROL_IDLE_TIMEOUT_SECONDS", 0.2)

    async def scenario():
        hub = RelayHub()
        control = FakeWebSocket()
        control_task = asyncio.create_task(
            hub.serve_agent_control("unit-idle", control, "work", "unit-agent", {"rdp"}, 1)
        )
        await asyncio.sleep(0.4)
        assert not control_task.done(), "control dropped before any heartbeat"
        await control._received.put({"type": "control-ping"})
        await asyncio.wait_for(control_task, 2)
        assert "unit-idle/unit-agent" not in hub._controls

    asyncio.run(scenario())


def test_v2_no_agent_is_typed_and_immediate():
    async def scenario():
        hub = RelayHub()
        home = FakeWebSocket()
        started = time.monotonic()
        await hub.serve_v2_client("unit-no-agent", home, "home")
        assert time.monotonic() - started < 0.5
        assert home.json_messages[-1]["type"] == "no-agent"
        assert home.close_code == 1000

    import time
    asyncio.run(scenario())


def test_legacy_client_is_translated_to_v2_control_offer():
    async def scenario():
        hub = RelayHub()
        control = FakeWebSocket()
        legacy_home = FakeWebSocket()
        agent = FakeWebSocket()
        control_task = asyncio.create_task(
            hub.serve_agent_control("unit-mixed", control, "work", "unit-agent", {"smb"}, 1)
        )
        for _ in range(50):
            if control.json_messages:
                break
            await asyncio.sleep(0.01)
        home_task = asyncio.create_task(
            hub.serve_client("unit-mixed", legacy_home, "old-home", False, "", "smb")
        )
        for _ in range(50):
            if len(control.json_messages) > 1:
                break
            await asyncio.sleep(0.01)
        offer = control.json_messages[1]
        assert offer["type"] == "session-offer"
        assert offer["resumable"] is False
        await control._received.put({"type": "accept", "session_id": offer["session_id"]})
        agent_task = asyncio.create_task(
            hub.serve_agent_session("unit-mixed", agent, "work-data", "unit-agent", offer["session_id"], False, "", "smb")
        )
        for _ in range(50):
            if legacy_home.text_messages and agent.json_messages:
                break
            await asyncio.sleep(0.01)
        assert legacy_home.text_messages == ["start " + offer["session_id"]]
        assert agent.json_messages[-1]["type"] == "session-ready"
        await legacy_home._received.put({"type": "websocket.receive", "bytes": b"legacy-smb"})
        for _ in range(50):
            if agent.byte_messages:
                break
            await asyncio.sleep(0.01)
        assert agent.byte_messages == [b"legacy-smb"]
        for task in (home_task, agent_task, control_task):
            task.cancel()
        await asyncio.gather(home_task, agent_task, control_task, return_exceptions=True)

    asyncio.run(scenario())


def test_v2_clipboard_channel_pairing():
    """The clipboard channel pairs and echoes its own service, never RDP."""
    async def scenario():
        hub = RelayHub()
        control = FakeWebSocket()
        home = FakeWebSocket()
        agent = FakeWebSocket()
        control_task = asyncio.create_task(
            hub.serve_agent_control("unit-clip", control, "work", "unit-agent", {"screen", "clipboard"}, 2)
        )
        for _ in range(50):
            if control.json_messages:
                break
            await asyncio.sleep(0.01)
        home_task = asyncio.create_task(
            hub.serve_v2_client("unit-clip", home, "home", True, "", "clipboard", heartbeat=True)
        )
        for _ in range(50):
            if len(control.json_messages) > 1:
                break
            await asyncio.sleep(0.01)
        offer = control.json_messages[1]
        assert offer["type"] == "session-offer"
        assert offer["service"] == "clipboard"
        await control._received.put({"type": "accept", "session_id": offer["session_id"], "heartbeat": True})
        agent_task = asyncio.create_task(
            hub.serve_agent_session(
                "unit-clip", agent, "work-data", "unit-agent",
                offer["session_id"], True, "", "clipboard",
            )
        )
        for _ in range(50):
            if home.json_messages and agent.json_messages:
                break
            await asyncio.sleep(0.01)
        assert home.json_messages[-1]["type"] == "session-ready"
        assert home.json_messages[-1]["service"] == "clipboard"
        assert agent.json_messages[-1]["service"] == "clipboard"
        for task in (control_task, home_task, agent_task):
            task.cancel()
        await asyncio.gather(control_task, home_task, agent_task, return_exceptions=True)

    asyncio.run(scenario())


def test_tcp_forward_service_names():
    for service in ("rdp", "screen", "clipboard", "tcp-1", "tcp-15432", "tcp-65535"):
        assert is_known_service(service)
    for service in ("tcp-", "tcp-0", "tcp-01", "tcp-65536", "tcp-1a", "udp-1", "ftp"):
        assert not is_known_service(service)


def test_v2_tcp_forward_pairing():
    async def scenario():
        hub = RelayHub()
        control = FakeWebSocket()
        home = FakeWebSocket()
        agent = FakeWebSocket()
        control_task = asyncio.create_task(
            hub.serve_agent_control("unit-tcp", control, "work", "unit-agent", {"rdp", "tcp-15432"}, 2)
        )
        for _ in range(50):
            if control.json_messages:
                break
            await asyncio.sleep(0.01)
        home_task = asyncio.create_task(hub.serve_v2_client("unit-tcp", home, "home", False, "", "tcp-15432"))
        for _ in range(50):
            if len(control.json_messages) > 1:
                break
            await asyncio.sleep(0.01)
        offer = control.json_messages[1]
        assert offer["service"] == "tcp-15432"
        await control._received.put({"type": "accept", "session_id": offer["session_id"]})
        agent_task = asyncio.create_task(
            hub.serve_agent_session("unit-tcp", agent, "work-data", "unit-agent", offer["session_id"], False, "", "tcp-15432")
        )
        for _ in range(50):
            if home.json_messages and agent.json_messages:
                break
            await asyncio.sleep(0.01)
        assert home.json_messages[-1]["type"] == "session-ready"
        assert home.json_messages[-1]["service"] == "tcp-15432"

        other = FakeWebSocket()
        await hub.serve_v2_client("unit-tcp", other, "home-2", False, "", "tcp-15433")
        assert other.json_messages[-1]["type"] == "no-agent"

        for task in (home_task, agent_task, control_task):
            task.cancel()
        await asyncio.gather(home_task, agent_task, control_task, return_exceptions=True)

    asyncio.run(scenario())
