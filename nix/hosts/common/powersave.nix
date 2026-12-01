# Power settings are listed explicitly. Don't use `powertop --auto-tune`: it
# can't skip individual settings, and it overrides sysctls set elsewhere.
{...}: {
  # Let idle PCI devices suspend, except Ethernet (class 0x0200): a suspended
  # NIC may not wake when its link returns. "bind" reapplies this after a driver
  # loads, as drivers can change it. USB devices keep the kernel default, which
  # only suspends hubs. USB Ethernet adapters therefore stay on.
  services.udev.extraRules = ''
    ACTION=="add|bind", SUBSYSTEM=="pci", ATTR{class}!="0x0200*", ATTR{power/control}="auto"
    ACTION=="add|bind", SUBSYSTEM=="pci", ATTR{class}=="0x0200*", ATTR{power/control}="on"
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
}
