package cli

import "testing"

func TestCDPConfigFromEnv(t *testing.T) {
	t.Setenv("DESK_CU_CDP_ENDPOINT", "http://127.0.0.1:9222")
	t.Setenv("DESK_CU_CDP_PORTS", "")
	config, err := cdpConfigFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if config.Endpoint != "http://127.0.0.1:9222" || len(config.Ports) != 0 {
		t.Fatalf("explicit config = %+v", config)
	}

	t.Setenv("DESK_CU_CDP_ENDPOINT", "")
	t.Setenv("DESK_CU_CDP_PORTS", "9333, 9334;9335")
	config, err = cdpConfigFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if len(config.Ports) != 3 || config.Ports[0] != 9333 || config.Ports[2] != 9335 {
		t.Fatalf("ports = %+v", config.Ports)
	}

	t.Setenv("DESK_CU_CDP_PORTS", "not-a-port")
	if _, err := cdpConfigFromEnv(); err == nil {
		t.Fatal("invalid DESK_CU_CDP_PORTS must fail")
	}
}
