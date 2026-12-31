/* SPDX-License-Identifier: GPL-2.0-only */
#include "store.c"
#include <assert.h>

static unsigned loads;
json_t *__real_json_loadb(const char *, size_t, size_t, json_error_t *);
json_t *
__wrap_json_loadb(const char *text, size_t size, size_t flags, json_error_t *error)
{
    ++loads;
    return __real_json_loadb(text, size, flags, error);
}

static void
test_parse(void)
{
    unsigned char data[] = "{\"key\":\"0123456789abcdefghijklmnopqrstuvwxyz\"}";
    size_t len = sizeof(data) - 1u;
    snag_json_projection(true);
    for (unsigned i = 0u; i < 8u; ++i) {
        json_t *value = snag_json_load_canonical_bounded(data, len, len, NULL, 0u);
        assert(value && json_object_del(value, "key") == 0);
        json_decref(value);
    }
    assert(loads == 1u);
    assert(!snag_json_load_canonical_bounded(data, len, len - 1u, NULL, 0u));
    data[8] = '"';
    assert(!snag_json_load_canonical_bounded(data, len, len, NULL, 0u));
    data[8] = '0';
    snag_json_projection(false);
    loads = 0u;
    json_t *fresh = snag_json_load_canonical_bounded(data, len, len, NULL, 0u);
    assert(fresh && loads == 1u);
    json_decref(fresh);
    for (size_t i = 8u; i < len - 2u; ++i) {
        unsigned char saved = data[i];
        data[i] = 0xffu;
        assert(!snag_utf8_valid(data, len, false));
        data[i] = 0u;
        assert(!snag_utf8_valid(data, len, true));
        data[i] = saved;
    }
}

static int
visit(void *opaque, const struct snag_binary_record *record, uint64_t seq,
    const struct snag_binary_cursor *before, const struct snag_binary_cursor *after,
    const char *type, json_t *data)
{
    unsigned *count = opaque;
    assert(seq == ++*count && before->next_seq == seq && after->next_seq == seq + 1u);
    assert(!type && !data && record->payload[0] == seq);
    return seq == 17u ? SNAG_JOURNAL_STOP_AFTER : 0;
}

int
main(void)
{
    test_parse();
    unsigned count = 0u;
    struct history_chunk chunk = {0};
    struct native_history_cut cut = {.chunk = &chunk, .visit = visit, .opaque = &count,
        .accepted.next_seq = 1u, .history.remaining = 65536u, .budget = 65536u};
    unsigned char byte;
    struct snag_binary_record record = {.payload = &byte, .size = 1u,
        .kind = SNAG_BINARY_PUBLIC_PROJECTION};
    for (byte = 1u; byte <= 64u; ++byte) {
        struct snag_binary_cursor after = {.next_seq = byte + 1u};
        assert(history_queue(&cut, &record, byte, &after) == 0);
    }
    assert(history_flush(&cut) == 1 && count == 17u && cut.accepted.next_seq == 18u);
    assert(!chunk.count && !chunk.used && !cut.ready);
    record.kind = SNAG_BINARY_TOOL_FINISHED;
    struct snag_binary_cursor after = {.next_seq = 19u};
    assert(history_queue(&cut, &record, 18u, &after) == 0);
    assert(history_flush(&cut) < 0 && cut.accepted.next_seq == 18u);
}
