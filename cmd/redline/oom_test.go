package main

import "testing"

func TestParseOOMEvents(t *testing.T) {
	out := `{"status":"oom","Type":"container","Action":"oom","Actor":{"ID":"a","Attributes":{"name":"rl-x-rl-lb-1","com.docker.compose.service":"rl-lb"}},"time":1700000000}
{"status":"oom","Type":"container","Action":"oom","Actor":{"ID":"b","Attributes":{"name":"rl-x-api-2","com.docker.compose.service":"api"}},"time":1700000005}
not json`
	evs := parseOOMEvents(out)
	if len(evs) != 2 || !evs[0].Infra || evs[1].Infra || evs[1].Service != "api" || evs[0].AtUnix != 1700000000 {
		t.Fatalf("%+v", evs)
	}
	if len(parseOOMEvents("")) != 0 {
		t.Fatal("empty")
	}
}
