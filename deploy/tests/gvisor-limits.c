#define _GNU_SOURCE
#include <errno.h>
#include <fcntl.h>
#include <pthread.h>
#include <signal.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/resource.h>
#include <sys/wait.h>
#include <unistd.h>

static pthread_mutex_t mutex = PTHREAD_MUTEX_INITIALIZER;
static pthread_cond_t condition = PTHREAD_COND_INITIALIZER;
static int released;

static void *wait_thread(void *unused) {
    (void)unused;
    pthread_mutex_lock(&mutex);
    while (!released) pthread_cond_wait(&condition, &mutex);
    pthread_mutex_unlock(&mutex);
    return NULL;
}

int main(int argc, char **argv) {
    if (argc != 3) return 2;
    int files = !strcmp(argv[1], "files");
    int threads = !strcmp(argv[1], "threads");
    if (!files && !threads && strcmp(argv[1], "processes")) return 2;
    char *end;
    long expected = strtol(argv[2], &end, 10);
    if (*end || expected < 1 || expected > 65536) return 2;
    alarm(60);
    int resource = files ? RLIMIT_NOFILE : RLIMIT_NPROC;
    struct rlimit limit;
    if (getrlimit(resource, &limit) || limit.rlim_cur != (rlim_t)expected || limit.rlim_max != (rlim_t)expected) return 3;
    struct rlimit higher = {expected + 1, expected + 1};
    errno = 0;
    int raise_denied = setrlimit(resource, &higher) == -1 && errno == EPERM;
    if (!raise_denied) return 4;
    pid_t child = fork();
    if (!child) {
        struct rlimit inherited;
        _exit(getrlimit(resource, &inherited) || inherited.rlim_cur != limit.rlim_cur || inherited.rlim_max != limit.rlim_max);
    }
    int status;
    if (child < 0 || waitpid(child, &status, 0) != child || !WIFEXITED(status) || WEXITSTATUS(status)) return 5;
    long count = 0;
    int failure = 0, recovered = 0;
    int *fds = calloc(expected + 1, sizeof(int));
    pid_t *pids = calloc(expected + 1, sizeof(pid_t));
    pthread_t *tids = calloc(expected + 1, sizeof(pthread_t));
    if (!fds || !pids || !tids) return 6;
    if (files) {
        for (; count <= expected; count++) {
            int fd = open("/dev/null", O_RDONLY | O_CLOEXEC);
            if (fd < 0) { failure = errno; break; }
            fds[count] = fd;
        }
        for (long i = 0; i < count; i++) close(fds[i]);
        int fd = open("/dev/null", O_RDONLY | O_CLOEXEC);
        recovered = fd >= 0;
        if (fd >= 0) close(fd);
    } else if (threads) {
        pthread_attr_t attr;
        pthread_attr_init(&attr);
        pthread_attr_setstacksize(&attr, 65536);
        for (; count <= expected; count++) {
            failure = pthread_create(&tids[count], &attr, wait_thread, NULL);
            if (failure) break;
        }
        pthread_mutex_lock(&mutex);
        released = 1;
        pthread_cond_broadcast(&condition);
        pthread_mutex_unlock(&mutex);
        for (long i = 0; i < count; i++) pthread_join(tids[i], NULL);
        pthread_t tid;
        recovered = pthread_create(&tid, &attr, wait_thread, NULL) == 0;
        if (recovered) pthread_join(tid, NULL);
        pthread_attr_destroy(&attr);
    } else {
        for (; count <= expected; count++) {
            pid_t pid = fork();
            if (pid < 0) { failure = errno; break; }
            if (!pid) { sleep(30); _exit(0); }
            pids[count] = pid;
        }
        for (long i = 0; i < count; i++) kill(pids[i], SIGKILL);
        for (long i = 0; i < count; i++) while (waitpid(pids[i], NULL, 0) < 0 && errno == EINTR) {}
        pid_t pid = fork();
        if (!pid) _exit(0);
        recovered = pid > 0 && waitpid(pid, &status, 0) == pid && WIFEXITED(status) && !WEXITSTATUS(status);
    }
    free(fds); free(pids); free(tids);
    int passed = count > 0 && count < expected && failure == (files ? EMFILE : EAGAIN) && recovered;
    printf("{\"mode\":\"%s\",\"soft\":%lu,\"hard\":%lu,\"created\":%ld,\"errno\":%d,\"raise_denied\":true,\"child_inherited\":true,\"recovered\":%s,\"passed\":%s}\n",
        argv[1], (unsigned long)limit.rlim_cur, (unsigned long)limit.rlim_max, count, failure, recovered ? "true" : "false", passed ? "true" : "false");
    return passed ? 0 : 7;
}
