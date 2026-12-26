/* SPDX-License-Identifier: GPL-2.0-only */
#include "base.h"

#include <assert.h>
#include <string.h>

/* Instrument only the test copy of base.c. Count work independently of CPU speed. */
static size_t decoded;

void
__cyg_profile_func_enter(void *function, void *caller)
{
    (void)caller;
    if (function == (void *)snag_utf8_decode) ++decoded;
}

void
__cyg_profile_func_exit(void *function, void *caller)
{
    (void)function;
    (void)caller;
}

int
main(void)
{
    unsigned char text[65536];
    memset(text, 'x', sizeof(text));
    for (size_t size = 64u; size <= sizeof(text); size *= 1024u) {
        decoded = 0u;
        assert(snag_utf8_valid(text, size, true));
        assert(decoded == 0u);
        text[size - 1u] = 0u;
        assert(!snag_utf8_valid(text, size, true));
        assert(snag_utf8_valid(text, size, false));
        memcpy(text + size - 3u, "\xe2\x82\xac", 3u);
        assert(snag_utf8_valid(text, size, true));
        assert(decoded == 1u);
        assert(!snag_utf8_valid(text, size - 1u, true));
        memset(text + size - 3u, 'x', 3u);
    }

    struct snag_sha256 prefix;
    char digest[SNAG_SHA256_HEX_LEN + 1u];
    snag_sha256_init(&prefix);
    snag_sha256_update(&prefix, "a", 1u);
    struct snag_sha256 copy = prefix;
    snag_sha256_update(&copy, "bc", 2u);
    assert(prefix.bit_count == 8u && copy.bit_count == 24u);
    snag_sha256_final_hex(&copy, digest);
    assert(!strcmp(digest, "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"));
    snag_sha256_final_hex(&prefix, digest);
    assert(!strcmp(digest, "ca978112ca1bbdcafac231b39a23dc4da786eff8147c4e72b9807785afee48bb"));
    return 0;
}
