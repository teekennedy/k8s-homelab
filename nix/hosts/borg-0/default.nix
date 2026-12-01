{...}: {
  imports = [
    ./network.nix
    ./nfs-mtls.nix
  ];

  # 10G port (eno1, RTL8127). The 2.5G port (eno2) isn't used.
  powersave.alwaysOnPciIds = ["10ec:8127"];

  # Memory-controller investigation, see nix/modules/memory-testing/README.md.
  services.memory-testing = {
    enable = true;
    biosSetup.enable = true;
  };
}
