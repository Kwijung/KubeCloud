package kubevirt

import "testing"

func TestConsoleWebSocketURLBuildsKubeVirtConsoleSubresourceURL(t *testing.T) {
	rawURL, err := consoleWebSocketURL("https://10.96.0.1:6443", "fjord-vms", "platform-portal-02", "console")
	if err != nil {
		t.Fatalf("build console websocket url: %v", err)
	}

	want := "wss://10.96.0.1:6443/apis/subresources.kubevirt.io/v1/namespaces/fjord-vms/virtualmachineinstances/platform-portal-02/console"
	if rawURL != want {
		t.Fatalf("expected %q, got %q", want, rawURL)
	}
}

func TestConsoleWebSocketURLRejectsUnsupportedScheme(t *testing.T) {
	if _, err := consoleWebSocketURL("ftp://10.96.0.1:6443", "fjord-vms", "platform-portal-02", "console"); err == nil {
		t.Fatalf("expected unsupported scheme error")
	}
}

func TestConsoleWebSocketURLForScreen(t *testing.T) {
	got, err := consoleWebSocketURL("https://10.0.0.1:6443", "fjord-vms", "platform-a", "vnc")
	want := "wss://10.0.0.1:6443/apis/subresources.kubevirt.io/v1/namespaces/fjord-vms/virtualmachineinstances/platform-a/vnc"
	if err != nil || got != want {
		t.Fatalf("%q %v", got, err)
	}
}

func TestScreenAndSerialSessionsAreSeparate(t *testing.T) {
	s := &ConsoleStreamer{}
	s.screens.begin("a")
	if s.ConsoleInUse("a") || !s.ScreenInUse("a") {
		t.Fatalf("serial in use %t, screen in use %t", s.ConsoleInUse("a"), s.ScreenInUse("a"))
	}
}
