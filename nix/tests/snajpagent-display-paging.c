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

int
main(void)
{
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
