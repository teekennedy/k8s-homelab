# memory-testing

Support for investigating a host's memory subsystem (borg-0's memory-controller
errors). Test runs, analysis and history live in the separate `ms02-memory`
repo. This module only produces and stores the data.

## `services.memory-testing.enable`

`memory-testing-collect` runs at boot, 5 minutes after boot, then every 30
minutes. It writes `/var/lib/memory-testing/boots/<boot time UTC>/`, persisted
in `/cache`:

| File | Collected | Contents |
|---|---|---|
| `meta.txt` | once | boot time and id, kernel, BIOS, CPU, microcode, BDAT address. The ME firmware version (`me_fw_version`) is added by the first collection that can read it |
| `bdat-acpi.bin`, `bdat-data.bin` | once | Intel BDAT table and the margin results it points to, if the BIOS publishes them |
| `dmidecode-memory.txt` | once | installed modules, including serial numbers |
| `bios-settings*.txt` | once | BIOS settings recorded by `bios-setup` before this boot, else the last recorded ones |
| `efivars-full.bin`, `efivars-full-before.bin` | once | every UEFI variable after and before the writes, in `dmpstore -s` format. Only on boots that came through `bios-setup`. Root-only, because they include secrets such as the BIOS passwords and `LoaderSystemToken`: **filter them before copying them elsewhere** (`ms02-memory`'s `collect.sh` does) |
| `bios-setup-output.txt`, `.raw` | once | what `setup_var.efi` printed for the writes: cleaned of the junk it prints after each value, and as printed |
| `temps.txt` | appended | DIMM (spd5118) and CPU package temperatures |
| `mce-this-boot.txt` | refreshed | kernel machine-check lines. The next boot finishes the previous boot's file from the journal, so a crash doesn't lose them |
| `rasdaemon-mce.txt`, `reboots.txt` | refreshed | full MCE history and reboot history |

## `services.memory-testing.biosSetup.enable`

Changes BIOS setup variables without a keyboard or a USB stick. The bootloader
installs an EDK2 shell, `setup_var.efi` and a `startup.nsh` into
`/boot/efi/memory-testing/`, plus a "BIOS setup (memory testing)" boot entry.

```sh
sudo bios-setup rmt-per-bit                # preset
sudo bios-setup 'SaSetup:0x1B5=0x0'        # raw write: RMT loop count auto
sudo bios-setup --dry-run rmt-off          # show what would be written
sudo bios-setup read                       # change nothing, record settings
```

`bios-setup` writes the queued `setup_var.efi` call to `/boot/memory-testing/action.nsh`
and makes the shell entry the one-shot boot entry (`bootctl set-oneshot`). It
then creates `/run/reboot-required`, so kured drains the node before rebooting.
Draining matters: a plain reboot of a node with Longhorn volumes attached tears
down their iSCSI devices under mounted filesystems and can hang the shutdown.
`--now` reboots immediately anyway, for when the cluster is unavailable.
`--poweroff` powers off instead, for swapping modules: it rewrites
`/run/reboot-command`, the script kured runs, to power off for this boot only.
The one-shot entry is an EFI variable, so it still runs on the next power on.
`startup.nsh` records the settings, applies the queued writes, records them
again and resets. Each recording is a short list of settings as text
(`readVariables`) plus a `dmpstore` dump of every variable, so a setting added
to the list later can still be read from earlier boots' dumps. The dump is
needed because Linux can't read the setup variables (boot-services only). The
next boot then trains memory with the new settings, and
`memory-testing-collect` moves the recordings into that boot's directory.

The offsets are from the MS-02 Ultra BIOS 1.04 (board ARWSA) IFR. The BIOS
menu's max frequency (`Setup:0xD77`) overwrites `SaSetup:0x19A` at boot, so writing `0x19A` has no lasting effect: change the frequency in the BIOS
menu. `bios-setup` refuses to run on any other board or BIOS version unless
given `--force`.
Selecting the boot entry by hand runs the same script: press ESC during the
5-second countdown to get an interactive shell instead.
