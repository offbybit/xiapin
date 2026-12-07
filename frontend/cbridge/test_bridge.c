#include "../../include/shuangpingpro_bridge.h"

#include <stdio.h>
#include <string.h>

int main(int argc, char** argv) {
    const char* dict_path = argc > 1 ? argv[1] : "../../data/shuangpin.dict";
    const char* userdb_dir = argc > 2 ? argv[2] : "/tmp/spp-cbridge-test-userdb";

    if (spp_global_init("", dict_path, userdb_dir) != 0) {
        fprintf(stderr, "spp_global_init failed (dict=%s)\n", dict_path);
        return 1;
    }

    uint64_t h = spp_engine_create();
    if (h == 0) {
        fprintf(stderr, "spp_engine_create failed\n");
        spp_global_shutdown();
        return 1;
    }

    if (spp_engine_set_scheme(h, "ms") != 0) {
        fprintf(stderr, "spp_engine_set_scheme(ms) failed\n");
        return 1;
    }
    spp_engine_focus_in(h, "c-smoke-test");

    const char* seq = "nihk"; /* MS: ni hao -> 你好 */
    for (int i = 0; seq[i] != '\0'; i++) {
        int act = spp_engine_process_key(h, (uint32_t)seq[i], 0, 0);
        if (act != SPP_ACTION_UPDATE) {
            fprintf(stderr, "expected SPP_ACTION_UPDATE for %c, got %d\n", seq[i], act);
            return 1;
        }
    }

    char preedit[128], cand0[128], committed[128];
    spp_engine_copy_preedit(h, preedit, sizeof(preedit));
    int n = spp_engine_get_page_candidate_count(h);
    spp_engine_copy_page_candidate(h, 0, cand0, sizeof(cand0));
    printf("cbridge: preedit=%s page_cands=%d top1=%s\n", preedit, n, cand0);

    if (n <= 0 || strcmp(cand0, "你好") != 0) {
        fprintf(stderr, "expected top1=你好, got %s\n", cand0);
        return 1;
    }

    int act = spp_engine_process_key(h, 0x0020, 0, 0); /* space */
    spp_engine_copy_commit_text(h, committed, sizeof(committed));
    printf("cbridge: commit_act=%d text=%s\n", act, committed);
    if (act != SPP_ACTION_COMMIT || strcmp(committed, "你好") != 0) {
        fprintf(stderr, "expected commit 你好, got act=%d text=%s\n", act, committed);
        return 1;
    }

    spp_engine_destroy(h);
    spp_global_shutdown();
    return 0;
}
