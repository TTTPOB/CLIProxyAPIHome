package main

/*
#include <stdint.h>
#include <unistd.h>
#define WINDOWS(value) "{\"ok\":true,\"result\":{\"groups\":[{\"displayName\":\"total\",\"buckets\":[" \
	"{\"window\":\"5h\",\"remainingFraction\":" value "},{\"window\":\"7d\",\"remainingFraction\":0.3}]}]}}"
#include <stdlib.h>
#include <string.h>

typedef struct { const char *ptr; size_t len; } buffer;
typedef struct {
	uint32_t abi_version;
	int (*call)(const char *, const uint8_t *, size_t, buffer *);
	void (*free_buffer)(void *, size_t);
	void (*shutdown)(void);
} plugin_api;

#define REGISTER(cap) "{\"ok\":true,\"result\":{\"schema_version\":1,\"metadata\":{" \
	"\"Name\":\"probe\",\"Version\":\"1.0.0\",\"Author\":\"test\"," \
	"\"GitHubRepository\":\"https://github.com/router-for-me/CLIProxyAPIHome\"}," \
	"\"capabilities\":{\"" cap "\":true}}}"

static int call(const char *method, const uint8_t *req, size_t len, buffer *res) {
	if (!strcmp(method, "plugin.register") || !strcmp(method, "plugin.reconfigure")) {
		res->ptr = REGISTER("quota_provider");
	} else if (!strcmp(method, "quota.describe")) {
		res->ptr = "{\"ok\":true,\"result\":{\"supported_providers\":[\"openai-compatible-fixture\"]}}";
	} else if (!strcmp(method, "quota.fetch")) {
		char *body = malloc(len + 1);
		if (!body) return 1;
		memcpy(body, req, len);
		body[len] = 0;
		if (strstr(body, "fixture-fail") || access("fixture-fail", F_OK) == 0) {
			res->ptr = "{\"ok\":true,\"result\":{}}";
		} else if (strstr(body, "fixture-empty")) {
			res->ptr = WINDOWS("0");
		} else if (strstr(body, "fixture-b")) {
			res->ptr = WINDOWS("0.4");
		} else {
			res->ptr = WINDOWS("0.7");
		}
		free(body);
	} else return 1;
	res->len = strlen(res->ptr);
	return 0;
}

// Responses point at static literals.
static void free_buffer(void *ptr, size_t len) {}
static void shutdown_plugin(void) {}
static void init_api(plugin_api *api) {
	api->abi_version = 1;
	api->call = call;
	api->free_buffer = free_buffer;
	api->shutdown = shutdown_plugin;
}
*/
import "C"

import "unsafe"

//export cliproxy_plugin_init
func cliproxy_plugin_init(host unsafe.Pointer, api *C.plugin_api) C.int {
	C.init_api(api)
	return 0
}

func main() {}
