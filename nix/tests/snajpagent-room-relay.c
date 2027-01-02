/* Exercise the compiled verifier callback without a live user session. */
#include "stop_evidence.c"
#include <assert.h>

static struct snag_irc_event next;

int
snag_irc_event_record_read(const char *type, const json_t *data, struct snag_irc_event *event)
{
    (void)type;
    (void)data;
    *event = next;
    return 0;
}

int
snag_binary_legacy_decode(const struct snag_binary_record *record, const char **type,
    json_t **data)
{
    (void)record;
    *type = "irc_event_v2";
    *data = NULL;
    return 0;
}

int
main(void)
{
    struct snag_binary_checkpoint_receipt receipt = {
        .generation = 1u, .image_size = 512u,
        .boundary = {.end = 512u, .previous = 96u, .next_seq = 6u}};
    struct snag_buf payload = {.max = 512u};
    assert(!snag_binary_checkpoint_receipt_encode(&payload, &receipt));
    struct snag_binary_record record = {.kind = SNAG_BINARY_CHECKPOINT_RECEIPT,
        .version = SNAG_BINARY_CHECKPOINT_RECEIPT_VERSION, .flags = SNAG_BINARY_RECORD_OPTIONAL,
        .payload = payload.data, .size = payload.len};
    struct snag_binary_anchor at = receipt.boundary;
    struct room_close_scope room = {.lead = true, .endpoint = "team/test",
        .connection = "test", .generation = 1u};
    struct room_close_scan closing = {0};
    struct snag_binary_record quit = {.kind = SNAG_BINARY_IRC_EVENT_V2};
    next = (struct snag_irc_event){.routed = true, .classified = true,
        .kind = SNAG_IRC_QUIT, .endpoint = "team/test", .room = "#team",
        .route = {.kind = SNAG_IRC_CHANNEL, .identity = SNAG_IRC_AGENT,
            .direction = SNAG_IRC_INCOMING, .connection = "test", .generation = 1u}};
    assert(room_close_record(&room, &closing, &quit, 1u, &at));
    assert(room_close_record(&room, &closing, &record, 1u, &at));
    assert(!closing.ended && !closing.disconnected);
    assert(room_close_record(&room, &closing, &quit, 1u, &at));
    assert(!room_close_record(&room, &closing, &record, 2u, &at));
    next.input = true;
    assert(!room_close_record(&room, &closing, &quit, 1u, &at));
    closing.ended = true;
    assert(room_close_record(&room, &closing, &record, 1u, &at));
    at.digest[0]++;
    assert(!room_close_checkpoint(&record, &at));
    at = receipt.boundary;
    record.active_time = true;
    assert(!room_close_checkpoint(&record, &at));
    record.active_time = false;
    record.kind++;
    assert(!room_close_checkpoint(&record, &at));
    record.kind--;
    record.size--;
    assert(!room_close_checkpoint(&record, &at));
    snag_buf_free(&payload);

    struct relay_scan scan = {.outgoing = true, .endpoint = "team/test", .count = 1u,
        .peers = {{.nick = "peer"}}, .pending = json_object()};
    assert(scan.pending);
    snag_sha256_init(&scan.peers[0].hash);
    next = (struct snag_irc_event){.routed = true, .kind = SNAG_IRC_MESSAGE,
        .endpoint = "team/test", .nick = "peer", .room = "#team", .text = "message",
        .route = {.kind = SNAG_IRC_CHANNEL, .identity = SNAG_IRC_AGENT,
            .direction = SNAG_IRC_OUTGOING, .send = "send", .delivery = SNAG_IRC_PENDING}};
    assert(!relay_event(&scan, NULL, 1, "irc_event_v2", NULL, NULL, 0));
    assert(json_object_size(scan.pending) == 1u);
    /* The closing marker from an earlier upgrade cannot settle a send. */
    struct relay_scan lead = {.outgoing = true, .failed_lead = true, .pending = json_object()};
    assert(lead.pending);
    assert(!relay_event(&lead, NULL, 1, "irc_event_v2", NULL, NULL, 0));
    assert(json_object_size(lead.pending) == 1u);
    next.route.delivery = SNAG_IRC_UNCERTAIN;
    assert(relay_event(&lead, NULL, 2, "irc_event_v2", NULL, NULL, 0) < 0);
    next.route.delivery = SNAG_IRC_WRITTEN;
    assert(relay_event(&lead, NULL, 2, "irc_event_v2", NULL, NULL, 0) < 0);
    next.route.delivery = SNAG_IRC_ACKNOWLEDGED;
    assert(!relay_event(&lead, NULL, 2, "irc_event_v2", NULL, NULL, 0));
    assert(!json_object_size(lead.pending));
    assert(relay_event(&lead, NULL, 3, "irc_event_v2", NULL, NULL, 0) < 0);
    json_decref(lead.pending);
    next.route.delivery = SNAG_IRC_PENDING;
    struct snag_irc_event message = next;
    next = (struct snag_irc_event){.kind = SNAG_IRC_DISCONNECTED, .classified = true,
        .endpoint = "team/test", .nick = "peer", .room = "#team", .text = "endpoint removed"};
    assert(!relay_event(&scan, NULL, 1, "irc_event", NULL, NULL, 0));
    assert(!scan.peers[0].seen && json_object_size(scan.pending) == 1u);
    next.input = true;
    assert(relay_event(&scan, NULL, 1, "irc_event", NULL, NULL, 0) < 0);
    next.input = false;
    next.endpoint[5] = 'x';
    assert(relay_event(&scan, NULL, 1, "irc_event", NULL, NULL, 0) < 0);
    next.endpoint[5] = 't';
    next.kind = SNAG_IRC_MESSAGE;
    assert(relay_event(&scan, NULL, 1, "irc_event", NULL, NULL, 0) < 0);
    next = message;
    next.route.delivery = SNAG_IRC_WRITTEN;
    assert(!relay_event(&scan, NULL, 2, "irc_event_v2", NULL, NULL, 0));
    assert(scan.peers[0].seen && !json_object_size(scan.pending));

    /* An old write is checked but does not enter the current digest. */
    struct snag_sha256 empty;
    snag_sha256_init(&empty);
    scan.after = 4;
    snag_sha256_init(&scan.peers[0].hash);
    next.route.delivery = SNAG_IRC_PENDING;
    assert(!relay_event(&scan, NULL, 3, "irc_event_v2", NULL, NULL, 0));
    assert(json_object_size(scan.pending) == 1u);
    next.route.delivery = SNAG_IRC_WRITTEN;
    assert(!relay_event(&scan, NULL, 4, "irc_event_v2", NULL, NULL, 0));
    assert(!json_object_size(scan.pending));
    char expected[SNAG_SHA256_HEX_LEN + 1u], digest[SNAG_SHA256_HEX_LEN + 1u];
    snag_sha256_final_hex(&empty, expected);
    snag_sha256_final_hex(&scan.peers[0].hash, digest);
    assert(!strcmp(expected, digest));
    snag_sha256_init(&scan.peers[0].hash);
    next.route.delivery = SNAG_IRC_PENDING;
    assert(!relay_event(&scan, NULL, 5, "irc_event_v2", NULL, NULL, 0));
    next.route.delivery = SNAG_IRC_WRITTEN;
    assert(!relay_event(&scan, NULL, 6, "irc_event_v2", NULL, NULL, 0));
    snag_sha256_final_hex(&scan.peers[0].hash, digest);
    assert(strcmp(expected, digest));

    /* A matched prior write is insufficient when a child could be live. */
    assert(relay_event(&scan, NULL, 3, "pinned_commands_updated", NULL, NULL, 0) < 0);
    assert(relay_event(&scan, NULL, 3, "irc_compact_configured", NULL, NULL, 0) < 0);
    next.route.direction = SNAG_IRC_INCOMING;
    next.input = true;
    assert(!relay_event(&scan, NULL, 4, "irc_event_v2", NULL, NULL, 0));
    assert(json_object_size(scan.pending) == 1u);
    json_t *admit = json_pack("{s:[i]}", "sequences", 4);
    assert(!relay_event(&scan, NULL, 5, "irc_admitted", admit, NULL, 0));
    assert(!json_object_size(scan.pending));
    json_decref(admit);
    json_decref(scan.pending);
    return 0;
}
