// SPDX-License-Identifier: MIT
pragma solidity 0.8.24;

// Test contracts for the Go toolset tests. They are placed in genesis as
// runtime code, so they keep no constructor state.

contract TestToken {
    mapping(address => uint256) public balanceOf;
    mapping(address => mapping(address => uint256)) public allowance;

    function name() external pure returns (string memory) { return "Test Token"; }
    function symbol() external pure returns (string memory) { return "TT"; }
    function decimals() external pure returns (uint8) { return 6; }

    function mint(address to, uint256 amount) external { balanceOf[to] += amount; }

    function transfer(address to, uint256 amount) external returns (bool) {
        require(balanceOf[msg.sender] >= amount, "insufficient balance");
        balanceOf[msg.sender] -= amount;
        balanceOf[to] += amount;
        return true;
    }

    function approve(address spender, uint256 amount) external returns (bool) {
        allowance[msg.sender][spender] = amount;
        return true;
    }
}

contract TestWETH {
    mapping(address => uint256) public balanceOf;

    function name() external pure returns (string memory) { return "Wrapped Ether"; }
    function symbol() external pure returns (string memory) { return "WETH"; }
    function decimals() external pure returns (uint8) { return 18; }

    function deposit() external payable { balanceOf[msg.sender] += msg.value; }

    function withdraw(uint256 wad) external {
        require(balanceOf[msg.sender] >= wad, "insufficient balance");
        balanceOf[msg.sender] -= wad;
        payable(msg.sender).transfer(wad);
    }
}

contract TestNFT {
    mapping(uint256 => address) public ownerOf;
    mapping(address => uint256) public balanceOf;

    function mint(address to, uint256 tokenId) external {
        require(ownerOf[tokenId] == address(0), "minted");
        ownerOf[tokenId] = to;
        balanceOf[to] += 1;
    }

    function transferFrom(address from, address to, uint256 tokenId) external {
        require(ownerOf[tokenId] == from, "not owner");
        require(msg.sender == from, "not approved");
        ownerOf[tokenId] = to;
        balanceOf[from] -= 1;
        balanceOf[to] += 1;
    }
}

contract TestFlowForwarder {
    mapping(bytes32 => int96) internal rates;

    function key(address token, address sender, address receiver) internal pure returns (bytes32) {
        return keccak256(abi.encode(token, sender, receiver));
    }

    function getFlowrate(address token, address sender, address receiver) external view returns (int96) {
        return rates[key(token, sender, receiver)];
    }

    function createFlow(address token, address sender, address receiver, int96 flowrate, bytes memory)
        external returns (bool)
    {
        require(sender == msg.sender, "sender");
        bytes32 k = key(token, sender, receiver);
        require(rates[k] == 0, "flow exists");
        require(flowrate > 0, "rate");
        rates[k] = flowrate;
        return true;
    }

    function updateFlow(address token, address sender, address receiver, int96 flowrate, bytes memory)
        external returns (bool)
    {
        require(sender == msg.sender, "sender");
        bytes32 k = key(token, sender, receiver);
        require(rates[k] != 0, "no flow");
        require(flowrate > 0, "rate");
        rates[k] = flowrate;
        return true;
    }

    function deleteFlow(address token, address sender, address receiver, bytes memory) external returns (bool) {
        require(sender == msg.sender, "sender");
        bytes32 k = key(token, sender, receiver);
        require(rates[k] != 0, "no flow");
        delete rates[k];
        return true;
    }
}

contract TestRegistrar {
    struct RegisterRequest {
        string name;
        address owner;
        uint256 duration;
        address resolver;
        bytes[] data;
        bool reverseRecord;
    }

    mapping(bytes32 => address) public owners;
    mapping(bytes32 => uint256) public resolverCalls;

    function register(RegisterRequest calldata request) external payable {
        require(msg.value >= 0.001 ether, "price");
        bytes32 label = keccak256(bytes(request.name));
        require(owners[label] == address(0), "taken");
        require(request.reverseRecord, "reverse");
        owners[label] = request.owner;
        resolverCalls[label] = request.data.length;
    }
}
