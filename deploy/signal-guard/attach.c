#include <bpf/libbpf.h>
#include <errno.h>
#include <stdio.h>
#include <string.h>

int main(int argc, char **argv)
{
    if (argc != 3) return 2;
    struct bpf_object *obj = bpf_object__open_file(argv[1], NULL);
    if (!obj) { perror("open"); return 1; }
    if (bpf_object__load(obj)) return 1;
    struct bpf_program *p = bpf_object__find_program_by_name(obj, "rdd_signals");
    if (!p) return 1;
    struct bpf_link *link = bpf_program__attach_lsm(p);
    if (!link) { perror("attach"); return 1; }
    int err = bpf_link__pin(link, argv[2]);
    if (err) fprintf(stderr, "pin: %s\n", strerror(-err));
    bpf_link__destroy(link);
    bpf_object__close(obj);
    return err != 0;
}
