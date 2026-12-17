//go:build ignore

/* steamblock: steam_api64.dll wrapper for REBE mock — blocks Steam achievement unlocks.
 * All exports are forwarded to steam_api64_o.dll (the original, renamed) except
 * SteamInternal_FindOrCreateUserInterface: when the game asks for the ISteamUserStats interface we give
 * that object a private copy of its vtable in which SetAchievement (slot 7), StoreStats (slot 10) and
 * IndicateAchievementProgress (slot 13) do nothing (slots verified from the flat API wrappers in this
 * steam_api64.dll: jmp [rax+0x38] / [rax+0x50] / [rax+0x68]).
 * Toggle: rebe_mock.ini next to the game exe:  [steam] block_achievements=1   (default 1 = blocked)
 * Log:    rebe_achievements.log next to the game exe. */
typedef unsigned long long u64;
typedef void *HANDLE;
#define WINAPI __stdcall
__declspec(dllimport) void *WINAPI LoadLibraryA(const char *);
__declspec(dllimport) void *WINAPI GetProcAddress(void *, const char *);
__declspec(dllimport) unsigned WINAPI GetPrivateProfileIntA(const char *, const char *, int, const char *);
__declspec(dllimport) unsigned WINAPI GetModuleFileNameA(void *, char *, unsigned);
__declspec(dllimport) HANDLE WINAPI CreateFileA(const char *, unsigned, unsigned, void *, unsigned, unsigned, HANDLE);
__declspec(dllimport) int WINAPI WriteFile(HANDLE, const void *, unsigned, unsigned *, void *);
__declspec(dllimport) int WINAPI CloseHandle(HANDLE);
__declspec(dllimport) void *WINAPI VirtualAlloc(void *, u64, unsigned, unsigned);

void *memset(void *d, int c, u64 n) { volatile unsigned char *p = (volatile unsigned char *)d; while (n--) *p++ = (unsigned char)c; return d; }

#define VT_SLOTS 64
static void *(*real_find)(int, const char *);
static void **new_vt;
static int blocking = -1;
static char dir[520];

static int slen(const char *s) { int n = 0; while (s && s[n]) n++; return n; }
static void scat(char *d, const char *s) { int n = slen(d); while (*s) d[n++] = *s++; d[n] = 0; }
static int starts(const char *s, const char *p) { while (*p) if (*s++ != *p++) return 0; return 1; }

static void init_dir(void) {
    if (dir[0]) return;
    GetModuleFileNameA(0, dir, 500);              /* game exe path -> keep directory */
    int n = slen(dir); while (n > 0 && dir[n - 1] != '\\' && dir[n - 1] != '/') n--; dir[n] = 0;
}
static void logline(const char *a, const char *b) {
    char path[600] = {0}, line[400] = {0};
    init_dir(); scat(path, dir); scat(path, "rebe_achievements.log");
    scat(line, a); if (b) { int k = slen(line), i = 0; while (b[i] && i < 200) line[k++] = b[i++]; line[k] = 0; }
    scat(line, "\r\n");
    HANDLE h = CreateFileA(path, 4 /*FILE_APPEND_DATA*/, 3, 0, 4 /*OPEN_ALWAYS*/, 0x80, 0);
    if (h != (HANDLE)-1) { unsigned w; WriteFile(h, line, slen(line), &w, 0); CloseHandle(h); }
}
static int is_blocking(void) {
    if (blocking < 0) {
        char ini[600] = {0}; init_dir(); scat(ini, dir); scat(ini, "rebe_mock.ini");
        blocking = GetPrivateProfileIntA("steam", "block_achievements", 1, ini) != 0;
        logline(blocking ? "steamblock loaded: achievements BLOCKED (rebe_mock.ini block_achievements=1)"
                         : "steamblock loaded: achievements ALLOWED (rebe_mock.ini block_achievements=0)", 0);
    }
    return blocking;
}

static int __cdecl fake_SetAchievement(void *self, const char *name) { (void)self; logline("BLOCKED SetAchievement ", name); return 1; }
static int __cdecl fake_StoreStats(void *self) { (void)self; logline("BLOCKED StoreStats", 0); return 1; }
static int __cdecl fake_IndicateProgress(void *self, const char *name, unsigned cur, unsigned max) {
    (void)self; (void)cur; (void)max; logline("BLOCKED IndicateAchievementProgress ", name); return 1; }

__declspec(dllexport) void *__cdecl SteamInternal_FindOrCreateUserInterface(int user, const char *ver) {
    if (!real_find) {
        void *m = LoadLibraryA("steam_api64_o.dll");
        real_find = m ? (void *(*)(int, const char *))GetProcAddress(m, "SteamInternal_FindOrCreateUserInterface") : 0;
        if (!real_find) { logline("ERROR: steam_api64_o.dll / SteamInternal_FindOrCreateUserInterface not found", 0); return 0; }
    }
    void *obj = real_find(user, ver);
    if (obj && ver && starts(ver, "STEAMUSERSTATS_INTERFACE_VERSION") && is_blocking()) {
        void **vt = *(void ***)obj;
        if (vt != new_vt) {
            if (!new_vt) new_vt = (void **)VirtualAlloc(0, VT_SLOTS * 8, 0x3000, 4 /*RW*/);
            if (new_vt) {
                for (int i = 0; i < VT_SLOTS; i++) new_vt[i] = vt[i];
                new_vt[7] = (void *)fake_SetAchievement;
                new_vt[10] = (void *)fake_StoreStats;
                new_vt[13] = (void *)fake_IndicateProgress;
                *(void ***)obj = new_vt;
                logline("hooked ISteamUserStats ", ver);
            } else logline("ERROR: VirtualAlloc failed, NOT blocking", 0);
        }
    }
    return obj;
}
