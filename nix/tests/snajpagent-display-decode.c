/* SPDX-License-Identifier: GPL-2.0-only */
#include "store.c"
#include <assert.h>

static _Atomic unsigned loads;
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

static bool
cancel(void *opaque)
{
    (void)opaque;
    return true;
}

static void
test_pipeline(void)
{
    struct snag_binary_event event = {.kind = SNAG_BINARY_RESPONSE_OUTPUT,
        .data.response_output = {.cycle = 1u, .item = {.kind = SNAG_BINARY_ITEM_ASSISTANT,
            .phase = SNAG_BINARY_PHASE_COMMENTARY,
            .provider_id = {(const unsigned char *)"id", 2u},
            .text = {(const unsigned char *)"text", 4u}}}};
    struct snag_buf payload = {.max = 4096u};
    assert(snag_binary_event_encode(&payload, &event) == 0);
    struct snag_binary_record record = {.payload = payload.data, .size = payload.len,
        .kind = event.kind, .version = snag_binary_event_version(event.kind)};
    struct history_chunk chunk = {0};
    struct native_history_cut cut = {.chunk = &chunk, .accepted.next_seq = 1u,
        .history.through.next_seq = 65u, .history.cancelled = cancel, .budget = 65536u};
    #pragma omp parallel num_threads(4)
    {
        #pragma omp masked
        {
            for (unsigned pass = 0; pass < 2; ++pass) {
                for (unsigned i = 1; i <= 64; ++i) {
                    struct snag_binary_cursor after = {.next_seq = i + 1u};
                    assert(history_queue(&cut, &record, i, &after) == 0);
                }
                /* Decoding starts before flush. Cancellation must also drain
                 * outstanding tasks on the second pass before slot reuse. */
                if (!pass) {
                    #pragma omp taskwait
                    for (size_t i = 0; i < 64; ++i)
                        assert(chunk.items[i].data && chunk.items[i].bytes);
                }
                assert(history_flush(&cut) < 0 && errno == ECANCELED);
                assert(!chunk.count && !chunk.used && !cut.ready && cut.accepted.next_seq == 1u);
            }
        }
    }
    snag_buf_free(&payload);
}

int
main(void)
{
    test_parse();
    test_pipeline();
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
