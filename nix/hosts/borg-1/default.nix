{...}: {
  imports = [
    ./nfs-mtls.nix
  ];

  # 2.5G ports (I226-V). Only enp1s0 is used. When suspended, it doesn't wake
  # when its link returns, and the spare ports may not notice a cable either.
  # The SFP+ card (82599) isn't used.
  powersave.alwaysOnPciIds = ["8086:125c"];
}
