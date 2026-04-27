"""Failure paths are exercised locally without SSH or privileged mutation."""
import importlib.util
import json
import pathlib
import subprocess
import socket
import ssl
import threading
import sys
import tempfile
import unittest
from unittest import mock

spec = importlib.util.spec_from_file_location("regional_hosts", pathlib.Path(__file__).with_name("regional-hosts.py"))
harness = importlib.util.module_from_spec(spec)
spec.loader.exec_module(harness)


class HostLifecycleTest(unittest.TestCase):
    def test_unacknowledged_mkdir_is_cleaned_and_verified(self):
        host = harness.Host("test-host", "test-user", "/test/socket", "/var/lib/rooklet-phase11-1234567890abcdef", lambda *args, **kwargs: None)
        with mock.patch.object(harness, "AgentSession", side_effect=OSError("startup failed")):
            with self.assertRaises(OSError):
                host.upload(pathlib.Path("unused.tar.gz"))
        self.assertTrue(host.staged)
        with mock.patch.object(host, "shell", return_value=json.dumps({"clean": True}).encode()) as call:
            host.cleanup()
        self.assertFalse(host.staged)
        script = call.call_args.args[0]
        self.assertIn("run ownership unverified", script)
        self.assertIn("--recover", script)

    def test_cleanup_disconnect_retains_unverified_state(self):
        host = harness.Host("test-host", "test-user", "/test/socket", "/var/lib/rooklet-phase11-1234567890abcdef", lambda *args, **kwargs: None)
        host.staged = True
        with mock.patch.object(host, "shell", side_effect=subprocess.TimeoutExpired("ssh", 35)):
            with self.assertRaises(subprocess.TimeoutExpired):
                host.cleanup()
        self.assertTrue(host.staged)

    def test_failed_cleanup_is_retried_on_finalization(self):
        host = harness.Host("test-host", "test-user", "/test/socket", "/var/lib/rooklet-phase11-1234567890abcdef", lambda *args, **kwargs: None)
        host.staged = True
        responses = [json.dumps({"clean": False, "private_state_removed": True}).encode(),
                     json.dumps({"clean": True}).encode()]
        with mock.patch.object(host, "shell", side_effect=responses) as call:
            with self.assertRaises(RuntimeError):
                host.cleanup()
            self.assertTrue(host.staged)
            host.cleanup()
            self.assertEqual(call.call_count, 2)
        self.assertFalse(host.staged)

    def test_broken_session_cleanup_uses_verified_recovery(self):
        host = harness.Host("test-host", "test-user", "/test/socket", "/var/lib/rooklet-phase11-1234567890abcdef", lambda *args, **kwargs: None)
        host.staged = True
        host.session = mock.Mock(closed=False)
        host.session.exchange.side_effect = EOFError("interrupted")
        with mock.patch.object(host, "shell", return_value=b'{"clean":true}') as recover:
            host.cleanup()
        self.assertIn("--recover", recover.call_args.args[0])
        self.assertFalse(host.staged)

    def test_malformed_cleanup_response_remains_pending(self):
        host = harness.Host("test-host", "test-user", "/test/socket", "/var/lib/rooklet-phase11-1234567890abcdef", lambda *args, **kwargs: None)
        host.staged = True
        with mock.patch.object(host, "shell", return_value=b'{"clean":"true"}'):
            with self.assertRaises(RuntimeError):
                host.cleanup()
        self.assertTrue(host.staged)

    def test_region_list_is_json_encoded(self):
        host = harness.Host("test-host", "test-user", "/test/socket", "/var/lib/rooklet-phase11-1234567890abcdef", lambda *args, **kwargs: None)
        with mock.patch.object(host, "agent") as call:
            host.write("state/regions.json", [{"Name": "home"}])
        self.assertEqual(json.loads(harness.base64.b64decode(call.call_args.kwargs["data"])), [{"Name": "home"}])


class DemoClockTest(unittest.TestCase):
    def test_all_observed_clocks_must_fit_bounded_validity(self):
        with tempfile.TemporaryDirectory() as directory:
            tls = pathlib.Path(directory)
            (tls / "validity.json").write_text(json.dumps({"not_before": 100, "not_after": 1000}))
            hosts = [mock.Mock(address="a"), mock.Mock(address="b")]
            for host in hosts:
                host.shell.return_value = b"293"  # Both VMs 607 seconds behind.
            emit = mock.Mock()
            with mock.patch.object(harness.time, "time", return_value=900):
                harness.check_certificate_clocks(hosts, tls, emit)
            self.assertEqual(emit.call_count, 2)
            hosts[1].shell.return_value = b"99"
            with mock.patch.object(harness.time, "time", return_value=900):
                with self.assertRaisesRegex(RuntimeError, "validity"):
                    harness.check_certificate_clocks(hosts, tls, emit)

    def test_observation_forward_keeps_remote_target_and_cleanup_spec(self):
        host = harness.Host("10.0.0.2", "user", "/socket", "/owned", mock.Mock())
        with mock.patch.object(harness, "free_port", return_value=1234), \
             mock.patch.object(harness, "command") as command:
            self.assertEqual(host.forward(5678, host.address), 1234)
        self.assertIn("127.0.0.1:1234:10.0.0.2:5678", command.call_args.args[0])
        self.assertEqual(host.forwards, ["127.0.0.1:1234:10.0.0.2:5678"])


class TLSReadinessTest(unittest.TestCase):
    def test_unsupported_client_fails_before_build_or_staging(self):
        args = ["regional-hosts.py", "--host-a", "a", "--host-b", "b",
                "--socket-a", "sa", "--socket-b", "sb", "--output", "/unused-output"]
        with mock.patch.object(harness.ssl, "HAS_TLSv1_3", False), \
             mock.patch.object(sys, "argv", args), \
             mock.patch.object(harness, "Host") as host, \
             mock.patch.object(harness, "build") as build, \
             mock.patch.object(pathlib.Path, "mkdir") as mkdir:
            with self.assertRaisesRegex(RuntimeError, "requires TLS 1.3"):
                harness.main()
        host.assert_not_called()
        build.assert_not_called()
        mkdir.assert_not_called()

    def test_direct_build_checks_client_before_work(self):
        with mock.patch.object(harness.ssl, "HAS_TLSv1_3", False), \
             mock.patch.object(pathlib.Path, "mkdir") as mkdir:
            with self.assertRaisesRegex(RuntimeError, "requires TLS 1.3"):
                harness.build(pathlib.Path("/unused"), mock.Mock())
        mkdir.assert_not_called()

    def test_deadline_closes_failed_connection(self):
        connection = mock.Mock()
        connection.connect.side_effect = ConnectionResetError("forward target unavailable")
        with mock.patch.object(harness.http.client, "HTTPSConnection", return_value=connection) as create, \
             mock.patch.object(harness.time, "monotonic", side_effect=[0, 0.25, 1, 1]), \
             mock.patch.object(harness.time, "sleep"):
            with self.assertRaises(TimeoutError) as failure:
                harness.wait_tls("localhost", 443, "ctx", seconds=1)
        self.assertIsInstance(failure.exception.__cause__, ConnectionResetError)
        self.assertEqual(create.call_args.kwargs["timeout"], 0.75)
        connection.close.assert_called_once()
        connection.request.assert_not_called()

    def test_invalid_identity_is_not_retried(self):
        connection = mock.Mock()
        connection.connect.side_effect = ssl.SSLCertVerificationError("wrong identity")
        with mock.patch.object(harness.http.client, "HTTPSConnection", return_value=connection):
            with self.assertRaises(ssl.SSLCertVerificationError):
                harness.wait_tls("localhost", 443, "ctx")
        connection.connect.assert_called_once()
        connection.close.assert_called_once()

    def test_mutating_api_failure_is_logged_without_replay(self):
        connection = mock.Mock()
        connection.request.side_effect = ConnectionResetError("ambiguous")
        emit = mock.Mock()
        with mock.patch.object(harness.http.client, "HTTPSConnection", return_value=connection):
            with self.assertRaises(ConnectionResetError):
                harness.API("localhost", 443, "ctx", emit).call("POST", "/v1/tokens", "secret")
        connection.request.assert_called_once()
        connection.close.assert_called_once()
        emit.assert_any_call("http_failure", method="POST", path="/v1/tokens", error="ConnectionResetError")
        self.assertNotIn("secret", str(emit.call_args_list))


class CertificateInteropTest(unittest.TestCase):
    def test_generated_certificates_load_and_verify_in_go(self):
        harness.require_tls13()
        # Exercise the real host openssl defaults against the runtime TLS stack.
        with tempfile.TemporaryDirectory(prefix="rooklet-cert-test-") as temp:
            directory = pathlib.Path(temp)
            tls = harness.certificates(directory, ["192.0.2.1", "192.0.2.2"])
            # Model a local SSH listener whose first connection is accepted but
            # reset before the target is ready. TCP acceptance must not suffice.
            server_ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
            server_ctx.minimum_version = ssl.TLSVersion.TLSv1_3
            server_ctx.load_cert_chain(str(tls / "control.crt"), str(tls / "control.key"))
            failures = []
            with socket.socket() as listener:
                listener.bind(("127.0.0.1", 0))
                listener.listen()
                listener.settimeout(5)
                def serve():
                    try:
                        raw, _ = listener.accept()
                        raw.close()
                        raw, _ = listener.accept()
                        with raw:
                            raw.settimeout(3)
                            with server_ctx.wrap_socket(raw, server_side=True):
                                pass
                    except Exception as error:
                        failures.append(error)
                thread = threading.Thread(target=serve, daemon=True)
                thread.start()
                try:
                    harness.wait_tls("127.0.0.1", listener.getsockname()[1], harness.tls_context(tls), seconds=5)
                finally:
                    thread.join(timeout=6)
                self.assertFalse(thread.is_alive())
                self.assertEqual(failures, [])
            verifier = directory / "verify.go"
            verifier.write_text(r'''package main
import (
    "crypto/ecdsa"
    "crypto/elliptic"
    "crypto/tls"
    "crypto/x509"
    "fmt"
    "os"
    "path/filepath"
    "time"
)
func check(err error) { if err != nil { panic(err) } }
func load(root, name string) *x509.Certificate {
    pair, err := tls.LoadX509KeyPair(filepath.Join(root, name+".crt"), filepath.Join(root, name+".key")); check(err)
    cert, err := x509.ParseCertificate(pair.Certificate[0]); check(err)
    key, ok := cert.PublicKey.(*ecdsa.PublicKey)
    if !ok || key.Curve != elliptic.P256() { panic("expected named P-256 key: " + name) }
    if cert.SignatureAlgorithm != x509.ECDSAWithSHA256 { panic("expected SHA256 signature: " + name) }
    return cert
}
func main() {
    root := os.Args[1]
    ca := load(root, "ca")
    check(ca.CheckSignatureFrom(ca))
    if ca.NotAfter.Sub(ca.NotBefore) != 24*time.Hour+15*time.Minute { panic("unexpected demo validity allowance") }
    roots := x509.NewCertPool(); roots.AddCert(ca)
    for _, name := range []string{"control", "gateway", "worker-home", "worker-away", "snapshot", "blob-home", "blob-away"} {
        cert := load(root, name)
        for _, usage := range []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth} {
            for _, observed := range []time.Time{time.Now(), time.Now().Add(-607*time.Second)} {
                _, err := cert.Verify(x509.VerifyOptions{Roots: roots, DNSName: name, KeyUsages: []x509.ExtKeyUsage{usage}, CurrentTime: observed}); check(err)
            }
            if _, err := cert.Verify(x509.VerifyOptions{Roots: roots, DNSName: name, CurrentTime: ca.NotBefore.Add(-time.Second)}); err == nil { panic("accepted clock outside backdate allowance") }
        }
        for _, address := range []string{"127.0.0.1", "192.0.2.1", "192.0.2.2"} { check(cert.VerifyHostname(address)) }
    }
    fmt.Println("all generated certificate/key pairs and mTLS chains verified")
}
''')
            result = subprocess.run(["go", "run", str(verifier), str(tls)],
                                    cwd=harness.REPO, capture_output=True, text=True, timeout=90)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)


if __name__ == "__main__":
    unittest.main()
