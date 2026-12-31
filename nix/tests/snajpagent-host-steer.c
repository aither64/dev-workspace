/* Interrupt a real host call, then check reply isolation on the same socket. */
#define _GNU_SOURCE
#include "app_internal.h"
#include "host_tool.h"
#include <assert.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/socket.h>
#include <unistd.h>

static int peer;
static const char first[] = "11111111111111111111111111111111";
static const char next[] = "22222222222222222222222222222222";
static bool answering;

static void
reply(const char *id, const char *text)
{
    char packet[256];
    int n = snprintf(packet, sizeof(packet),
        "{\"v\":2,\"type\":\"result\",\"call_id\":\"%s\",\"status\":\"committed\",\"output\":\"%s\"}",
        id, text);
    assert(n > 0 && (size_t)n < sizeof(packet));
    assert(send(peer, packet, (size_t)n, 0) == n);
}

static void
received(const char *id)
{
    char data[1024];
    ssize_t n = recv(peer, data, sizeof(data), MSG_DONTWAIT);
    assert(n > 0);
    json_t *call = json_loadb(data, (size_t)n, 0, NULL);
    assert(!strcmp(json_string_value(json_object_get(call, "call_id")), id));
    json_decref(call);
}

bool
__wrap_snag_app_context_cancelled(void *opaque)
{
    (void)opaque;
    return false;
}

int
__wrap_snag_app_active_input_pump(void *opaque, unsigned int timeout_ms)
{
    (void)opaque;
    (void)timeout_ms;
    if (!answering) return 1;
    received(next);
    reply(next, "fresh");
    return 0;
}

static void
run(struct snag_host_tool *tool, const char *id, const char *expected)
{
    static struct app_state app;
    app.session.active_turn = true;
    struct snag_response_item call = {
        .kind = SNAG_ITEM_TOOL_CALL, .call_id = id, .arguments = json_object()};
    json_t *result = NULL;
    assert(snag_host_tool_run(&app, tool, &call, &result) == 0);
    char *text = json_dumps(result, 0);
    assert(text && strstr(text, expected) && !strstr(text, "stale"));
    free(text);
    json_decref(result);
    json_decref(call.arguments);
}

int
main(void)
{
    for (int bad = 0; bad < 2; ++bad) {
        int fd[2], on = 1;
        assert(socketpair(AF_UNIX, SOCK_SEQPACKET, 0, fd) == 0);
        assert(setsockopt(fd[0], SOL_SOCKET, SO_PASSCRED, &on, sizeof(on)) == 0);
        struct snag_host_tool tool = {.fd = fd[0], .version = 2,
            .pid = getpid(), .uid = getuid(), .gid = getgid(), .name = "monitor_operation"};
        peer = fd[1];
        answering = false;
        run(&tool, first, "unknown");
        assert(tool.fd == fd[0]);
        received(first);
        run(&tool, next, "not submitted");
        char byte;
        assert(recv(peer, &byte, 1, MSG_DONTWAIT) < 0);
        reply(bad ? next : first, "stale");
        answering = true;
        run(&tool, next, bad ? "not submitted" : "fresh");
        assert(tool.fd == (bad ? -1 : fd[0]));
        snag_host_tool_close(&tool);
        close(peer);
    }
}
