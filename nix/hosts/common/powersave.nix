# Power settings are listed explicitly. Don't use `powertop --auto-tune`: it
# can't skip individual settings, and it overrides sysctls set elsewhere.
{
  config,
  lib,
  ...
}: {
  options.powersave.alwaysOnPciIds = lib.mkOption {
    type = lib.types.listOf (lib.types.strMatching "[0-9a-f]{4}:[0-9a-f]{4}");
    default = [];
    example = ["8086:125c"];
    description = ''
      PCI devices that must not suspend, as vendor:device IDs. List the NIC each
      host uses: a suspended NIC may not wake when its link returns. An ID
      matches every device of that model, and unlike a PCI address, it doesn't
      change when other hardware is added.
    '';
  };

  config = {
    # Let idle PCI devices suspend, except those in alwaysOnPciIds. "bind"
    # reapplies this after a driver loads, as drivers can change it. USB devices
    # keep the kernel default, which only suspends hubs. USB Ethernet adapters
    # therefore stay on.
    services.udev.extraRules = ''
      ACTION!="add|bind", GOTO="pci_power_end"
      SUBSYSTEM!="pci", GOTO="pci_power_end"
      ${lib.concatMapStringsSep "\n" (id: let
        ids = lib.splitString ":" id;
      in ''ATTR{vendor}=="0x${lib.elemAt ids 0}", ATTR{device}=="0x${lib.elemAt ids 1}", ATTR{power/control}="on", GOTO="pci_power_end"'')
      config.powersave.alwaysOnPciIds}
      ATTR{power/control}="auto"
      LABEL="pci_power_end"
    '';

    # Wake disks to write back dirty pages every 15s instead of every 5s.
    boot.kernel.sysctl."vm.dirty_writeback_centisecs" = 1500;

    systemd.services.power-tune = {
      description = "Power Management tunings";
      wantedBy = ["multi-user.target"];
      after = ["multi-user.target"];
      enableStrictShellChecks = true;
      script = ''
        set -euo pipefail

        # Disable SATA ALPM, which adds latency on wake
        for policy in /sys/class/scsi_host/host*/link_power_management_policy; do
          [ -f "$policy" ] && echo max_performance > "$policy"
        done

        # Disable NVMe APST (Autonomous Power State Transitions)
        for ctrl in /sys/class/nvme/nvme*/power/pm_qos_latency_tolerance_us; do
          [ -f "$ctrl" ] && echo 0 > "$ctrl"
        done

        # Set CPU scaling governor to powersave mode
        echo powersave | tee /sys/devices/system/cpu/cpu*/cpufreq/scaling_governor

        # For intel processors that support hardware P-states, specify the energy performance preference
        # https://docs.kernel.org/admin-guide/pm/intel_epb.html
        if ls /sys/devices/system/cpu/cpufreq/policy*/energy_performance_preference 2>/dev/null; then
          echo power | tee /sys/devices/system/cpu/cpufreq/policy*/energy_performance_preference
        fi
      '';
      serviceConfig.Type = "oneshot";
    };
  };
}
