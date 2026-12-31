/* SPDX-License-Identifier: GPL-2.0-only */
#include "history_helper.c"
#include <assert.h>

static void
check(struct display_rows *window, uint64_t before)
{
    struct display_page *page = calloc(1u, sizeof(*page));
    assert(page);
    page->through = 2000u;
    page->before = before;
    assert(display_restore_rows(page, window));
    assert(page->visible.count == SNAG_HISTORY_ROWS && page->visible.more);
    for (size_t i = 0; i < SNAG_HISTORY_ROWS; ++i) {
        struct display_group *group = &page->visible.groups[i];
        assert(group->seq == before - SNAG_HISTORY_ROWS + i);
        assert(json_object_del(json_array_get(group->rows, 0u), "text") == 0);
    }
    display_page_free(page);
}

static void
check_totals(void)
{
    struct team_sample sample = {0};
    struct snag_binary_record event = {.kind = SNAG_BINARY_SESSION_CREATED, .timestamp_ms = 1};
    assert(team_event(&sample, &event, 1) == 0);
    event.kind = SNAG_BINARY_STEERING_ADDED;
    assert(team_event(&sample, &event, 2) == 0);
    event.kind = SNAG_BINARY_TOOL_STARTED;
    assert(team_event(&sample, &event, 3) == 0);
    event.kind = SNAG_BINARY_RESPONSE_OUTPUT;
    assert(team_event(&sample, &event, 4) == 0);
    event.kind = SNAG_BINARY_FUTURE_TURN_QUEUED;
    assert(team_event(&sample, &event, 5) == 0);
    assert(sample.received == 1 && sample.tools == 1 && !sample.sent);
    event.kind = SNAG_BINARY_TURN_STARTED;
    assert(team_event(&sample, &event, 6) < 0);
    struct snag_binary_event turn = {.kind = SNAG_BINARY_TURN_STARTED};
    for (unsigned i = 0; i < 4; ++i) {
        turn.data.started.origin = (enum snag_binary_turn_origin)i;
        event.timestamp_ms += 10;
        event.kind = SNAG_BINARY_TURN_STARTED;
        assert(team_decoded(&sample, &event, 6 + 2 * i, &turn) == 0);
        event.timestamp_ms += 20;
        event.kind = SNAG_BINARY_TURN_COMPLETED;
        struct snag_binary_event end = {.kind = SNAG_BINARY_TURN_COMPLETED};
        assert(team_decoded(&sample, &event, 7 + 2 * i, &end) == 0);
    }
    /* Only direct and consumed queued inputs, plus the steer above. */
    assert(sample.received == 3 && sample.totals.work == 80 && sample.totals.idle == 40);
    struct snag_binary_event irc = {.kind = SNAG_BINARY_IRC_ADMITTED};
    irc.data.irc_admitted.input.kind = SNAG_BINARY_STEERING_ADDED;
    assert(team_decoded(&sample, &event, 14, &irc) == 0 && sample.received == 4);
}

int
main(void)
{
    check_totals();
    struct display_page *page = calloc(1u, sizeof(*page));
    assert(page);
    struct display_rows *window = &page->visible;
    struct display_past *past = window->past = calloc(1u, sizeof(*past));
    assert(past);
    past->cuts[0].boundary.next_seq = 2001u;
    for (uint64_t seq = 1u; seq <= 2000u; ++seq) {
        json_t *rows = json_pack("[{s:s,s:s}]", "role", seq == 60u ? "tool" : "assistant",
            "text", "sample");
        assert(rows && display_add(window, seq, rows, true) == 0);
        json_decref(rows);
        if (seq == 190u) {
            assert(past->removed[0] == 101u && past->groups[0].seq == 60u);
            assert(past->first_more == 102u);
        }
    }
    assert(past->count == DISPLAY_PAST_GROUPS && past->floor);
    assert(!display_find_cut(past, 2000u, past->floor));
    assert(!display_find_cut(past, 1999u, 1800u));
    check(window, 1950u);
    check(window, 1800u);
    check(window, 1800u);
    past->different_budget = true;
    assert(!display_find_cut(past, 2000u, 1800u));
    display_page_free(page);
}
