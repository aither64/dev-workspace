/* SPDX-License-Identifier: GPL-2.0-only */
#include "store.c"
#include <assert.h>

static void
test_prefix(size_t size)
{
    FILE *journal = tmpfile(), *index = tmpfile();
    assert(journal && index);
    struct snag_binary_session state = {.tree.count = 1u,
        .boundary = {.next_seq = 2u, .end = SNAG_BINARY_HEADER_SIZE + size}};
    struct snag_session view = {.log_fd = fileno(journal), .binary = &state};
    struct snag_history_scan old = {.view = &view, .sequential = true};
    int64_t end;
    assert(!snag_binary_index_end(1u, &end));
    size_t entries = (size_t)end - SNAG_BINARY_INDEX_HEADER_SIZE;
    unsigned char data[65537] = {1};
    assert(entries <= sizeof(data) && size <= sizeof(data));
    assert(pwrite(view.log_fd, data, size, SNAG_BINARY_HEADER_SIZE) == (ssize_t)size);
    assert(pwrite(fileno(index), data, entries, SNAG_BINARY_INDEX_HEADER_SIZE) == (ssize_t)entries);
    old.comparison.collect = true;
    snag_sha256_init(&old.comparison.journal);
    snag_sha256_update(&old.comparison.journal, data, size);
    snag_sha256_init(&old.comparison.index);
    snag_sha256_update(&old.comparison.index, data, entries);
    struct snag_history_frontier *saved = snag_history_scan_save(&old);
    assert(saved);
    /* Both exact and extended cuts must skip every old batch. A changed
     * source must leave the fresh scan at record one, ready to replay. */
    enum { EXACT, APPEND, HEADER, JOURNAL, INDEX, SHORT, CASES };
    for (int i = 0; i < CASES; ++i) {
        struct snag_binary_session pending = {.boundary.next_seq = 1u};
        struct snag_history_scan scan = {.view = &view, .pending = &pending,
            .index_fd = fileno(index), .stamped = true, .frozen.offset = state.boundary.end,
            .comparison = {.matched = true, .prefix = state.boundary}};
        if (i == APPEND) {
            assert(pwrite(view.log_fd, data, 1, scan.frozen.offset) == 1);
            ++scan.frozen.offset;
        }
        if (i == HEADER) ++scan.first.before.digest[0];
        if (i == JOURNAL) assert(pwrite(view.log_fd, "X", 1, state.boundary.end - 1) == 1);
        if (i == INDEX) assert(pwrite(scan.index_fd, "X", 1, end - 1) == 1);
        if (i == SHORT) assert(!ftruncate(view.log_fd, state.boundary.end - 1));
        snag_history_scan_reuse(&scan, saved);
        bool reused = i == EXACT || i == APPEND;
        assert(scan.comparison.prefix_matched == reused);
        assert(pending.boundary.next_seq == (reused ? 2u : 1u));
        assert(pending.tree.count == (reused ? 1u : 0u));
        if (i == JOURNAL) assert(pwrite(view.log_fd, data + size - 1, 1, state.boundary.end - 1) == 1);
        if (i == INDEX) assert(pwrite(scan.index_fd, data + entries - 1, 1, end - 1) == 1);
    }
    free(saved);
    fclose(index);
    fclose(journal);
}

static bool
slice_due(void *opaque)
{
    size_t *checks = opaque;
    ++*checks;
    return true;
}

/* Exercise the normal comparison and staging code on a compressed batch.
 * The decoded size charged to the stage budget counts actual work. */
static void
test_staging(void)
{
    FILE *journal = tmpfile(), *index = tmpfile();
    assert(journal && index);
    struct snag_binary_identity id = {.id = {1u}, .created_ms = 123u};
    unsigned char header[SNAG_BINARY_HEADER_SIZE], ih[SNAG_BINARY_INDEX_HEADER_SIZE];
    snag_binary_optimized_header_encode(header, &id);
    struct snag_binary_anchor initial, after, tail;
    assert(!snag_binary_header_decode(header, sizeof(header), &id, &initial));
    snag_binary_index_header_encode(ih, &id);
    assert(!snag_write_full(fileno(journal), header, sizeof(header)));
    assert(!snag_write_full(fileno(index), ih, sizeof(ih)));
    struct snag_buf decoded = {.max = SNAG_BINARY_BATCH_MAX};
    struct snag_buf wire = {.max = SIZE_MAX};
    struct snag_buf entries = {.max = SNAG_BINARY_INDEX_TREE_BATCH_MAX};
    struct snag_binary_index_tree tree = {0};
    unsigned char payload[32768] = {0};
    struct snag_binary_record event = {.kind = 7u, .version = 1u,
        .timestamp_ms = 124u, .payload = payload, .size = sizeof(payload)};
    assert(!snag_binary_batch_encode(&decoded, &initial, &event, 1u, 0u, &after));
    assert(!snag_binary_batch_pack(&wire, &decoded, &initial, &after));
    assert(wire.len < decoded.len);
    size_t first = decoded.len;
    assert(!snag_binary_index_tree_append_batch(&entries, &tree, &id,
        &initial, &after, decoded.data, decoded.len));
    assert(!snag_write_full(fileno(journal), wire.data, wire.len));
    assert(!snag_write_full(fileno(index), entries.data, entries.len));

    struct snag_session view = {.log_fd = fileno(journal)};
    struct snag_history_frontier *saved = NULL;
    enum { ORDINARY, COLD, EXACT, APPENDED, EXPIRED };
    for (int pass = ORDINARY; pass <= EXPIRED; ++pass) {
        struct snag_binary_session state = {.identity = id, .boundary = initial};
        struct snag_history_scan scan = {.view = &view, .pending = &state,
            .index_fd = fileno(index), .stamped = true, .first.before = initial};
        snag_history_scan_compare_index(&scan);
        if (pass == APPENDED) {
            snag_buf_reset(&decoded);
            snag_buf_reset(&entries);
            snag_buf_reset(&wire);
            event.timestamp_ms++;
            assert(!snag_binary_batch_encode(&decoded, &after, &event, 1u, 0u, &tail));
            assert(!snag_binary_batch_pack(&wire, &decoded, &after, &tail));
            assert(!snag_binary_index_tree_append_batch(&entries, &tree, &id,
                &after, &tail, decoded.data, decoded.len));
            assert(!snag_write_full(fileno(journal), wire.data, wire.len));
            assert(!snag_write_full(fileno(index), entries.data, entries.len));
        }
        size_t checks = 0;
        if (pass == EXPIRED) snag_history_scan_set_yield(&scan, slice_due, &checks);
        const struct snag_binary_anchor *cut = pass < APPENDED ? &after : &tail;
        scan.frozen.offset = cut->end;
        if (pass != ORDINARY) snag_history_scan_reuse(&scan, saved);
        struct snag_sha256 journal_before = scan.comparison.journal, index_before = scan.comparison.index;
        bool reused = pass == EXACT || pass == APPENDED;
        assert(state.boundary.next_seq == (reused ? after.next_seq : initial.next_seq));
        size_t budget = SNAG_BINARY_BATCH_MAX;
        bool partial = false;
        int rc = native_history_stage_batches(&view, &state, cut->end, false,
            &partial, &budget, &scan.comparison, &scan.yield);
        if (pass == EXPIRED) {
            assert(rc == 2 && checks >= 2 && state.boundary.next_seq == after.next_seq);
            rc = native_history_stage_batches(&view, &state, cut->end, false,
                &partial, &budget, &scan.comparison, NULL);
        }
        assert(!rc && !partial && scan.comparison.matched);
        assert(SNAG_BINARY_BATCH_MAX - budget ==
            (reused ? 0u : first) + (pass >= APPENDED ? decoded.len : 0u));
        unsigned char expected[32], actual[32];
        assert(!snag_binary_index_tree_root(&state.tree, actual));
        assert(!snag_binary_index_tree_root(&tree, expected));
        assert(!memcmp(expected, actual, sizeof(actual)));
        if (pass == ORDINARY) {
            assert(!scan.comparison.collect);
            assert(!memcmp(&journal_before, &scan.comparison.journal, sizeof(journal_before)));
            assert(!memcmp(&index_before, &scan.comparison.index, sizeof(index_before)));
        }
        if (pass == COLD) {
            view.binary = &state;
            scan.pending = NULL;
            scan.sequential = true;
            saved = snag_history_scan_save(&scan);
            assert(saved);
            view.binary = NULL;
        }
    }
    free(saved);
    snag_buf_free(&entries);
    snag_buf_free(&decoded);
    snag_buf_free(&wire);
    fclose(index);
    fclose(journal);
}

int
main(void)
{
    test_staging();
    test_prefix(1u);
    test_prefix(65537u);
}
