// SPDX-License-Identifier: MIT
// Minimal mocks of the DEX contracts the dex toolsets call (Uniswap V3 /
// PancakeSwap V3 periphery, Aerodrome Slipstream, MasterChef V3, CL gauges).
// They implement the same ABI as the real contracts with toy economics.
//
// Rebuild mocks.json after editing (needs Foundry):
//   go generate ./toolsets/internal/dex/dextest
pragma solidity ^0.8.28;

interface IERC721Receiver {
    function onERC721Received(address operator, address from, uint256 tokenId, bytes calldata data)
        external
        returns (bytes4);
}

/// ERC-20 anyone may mint; deposit() wraps ETH like WETH9. A strict token
/// behaves like USDT: changing a non-zero allowance to another non-zero
/// value reverts.
contract MockToken {
    string public name;
    string public symbol;
    uint8 public decimals;
    bool public strict;
    mapping(address => uint256) public balanceOf;
    mapping(address => mapping(address => uint256)) public allowance;

    event Transfer(address indexed from, address indexed to, uint256 value);
    event Approval(address indexed owner, address indexed spender, uint256 value);

    constructor(string memory name_, string memory symbol_, uint8 decimals_, bool strict_) {
        name = name_;
        symbol = symbol_;
        decimals = decimals_;
        strict = strict_;
    }

    function mint(address to, uint256 value) external {
        balanceOf[to] += value;
        emit Transfer(address(0), to, value);
    }

    function deposit() external payable {
        balanceOf[msg.sender] += msg.value;
        emit Transfer(address(0), msg.sender, msg.value);
    }

    function approve(address spender, uint256 value) external returns (bool) {
        if (strict) require(value == 0 || allowance[msg.sender][spender] == 0, "reset allowance first");
        allowance[msg.sender][spender] = value;
        emit Approval(msg.sender, spender, value);
        return true;
    }

    function transfer(address to, uint256 value) external returns (bool) {
        _move(msg.sender, to, value);
        return true;
    }

    function transferFrom(address from, address to, uint256 value) external returns (bool) {
        uint256 allowed = allowance[from][msg.sender];
        require(allowed >= value, "insufficient allowance");
        allowance[from][msg.sender] = allowed - value;
        _move(from, to, value);
        return true;
    }

    function _move(address from, address to, uint256 value) internal {
        require(balanceOf[from] >= value, "insufficient balance");
        balanceOf[from] -= value;
        balanceOf[to] += value;
        emit Transfer(from, to, value);
    }
}

/// QuoterV2 + SwapRouter + Factory + Voter in one contract, for both the
/// fee-keyed (Uniswap/PancakeSwap) and tick-spacing-keyed (Slipstream)
/// ABIs. rate[key] is the output per 1e18 input; zero means no pool.
contract MockDex {
    address public weth;
    mapping(int24 => uint256) public rate;
    mapping(bytes32 => address) internal pools;
    mapping(address => address) public gauges;

    struct V3QuoteParams {
        address tokenIn;
        address tokenOut;
        uint256 amountIn;
        uint24 fee;
        uint160 sqrtPriceLimitX96;
    }

    struct CLQuoteParams {
        address tokenIn;
        address tokenOut;
        uint256 amountIn;
        int24 tickSpacing;
        uint160 sqrtPriceLimitX96;
    }

    struct V3SwapParams {
        address tokenIn;
        address tokenOut;
        uint24 fee;
        address recipient;
        uint256 amountIn;
        uint256 amountOutMinimum;
        uint160 sqrtPriceLimitX96;
    }

    struct CLSwapParams {
        address tokenIn;
        address tokenOut;
        int24 tickSpacing;
        address recipient;
        uint256 deadline;
        uint256 amountIn;
        uint256 amountOutMinimum;
        uint160 sqrtPriceLimitX96;
    }

    constructor(address weth_) {
        weth = weth_;
    }

    function setRate(int24 key, uint256 value) external {
        rate[key] = value;
    }

    function setPool(address a, address b, int24 key, address pool) external {
        pools[_poolKey(a, b, key)] = pool;
    }

    function setGauge(address pool, address gauge) external {
        gauges[pool] = gauge;
    }

    function getPool(address a, address b, uint24 fee) external view returns (address) {
        return pools[_poolKey(a, b, int24(fee))];
    }

    function getPool(address a, address b, int24 tickSpacing) external view returns (address) {
        return pools[_poolKey(a, b, tickSpacing)];
    }

    function quoteExactInputSingle(V3QuoteParams calldata p)
        external
        view
        returns (uint256, uint160, uint32, uint256)
    {
        return _quote(p.tokenIn, p.tokenOut, p.amountIn, int24(p.fee));
    }

    function quoteExactInputSingle(CLQuoteParams calldata p)
        external
        view
        returns (uint256, uint160, uint32, uint256)
    {
        return _quote(p.tokenIn, p.tokenOut, p.amountIn, p.tickSpacing);
    }

    function exactInputSingle(V3SwapParams calldata p) external payable returns (uint256) {
        return _swap(p.tokenIn, p.tokenOut, int24(p.fee), p.recipient, p.amountIn, p.amountOutMinimum);
    }

    function exactInputSingle(CLSwapParams calldata p) external payable returns (uint256) {
        require(block.timestamp <= p.deadline, "Transaction too old");
        return _swap(p.tokenIn, p.tokenOut, p.tickSpacing, p.recipient, p.amountIn, p.amountOutMinimum);
    }

    function _poolKey(address a, address b, int24 key) internal pure returns (bytes32) {
        (address t0, address t1) = a < b ? (a, b) : (b, a);
        return keccak256(abi.encode(t0, t1, key));
    }

    function _quote(address tokenIn, address tokenOut, uint256 amountIn, int24 key)
        internal
        view
        returns (uint256, uint160, uint32, uint256)
    {
        require(tokenIn != tokenOut, "same token");
        uint256 r = rate[key];
        require(r != 0, "no pool");
        return (amountIn * r / 1e18, 0, 1, 80000 + uint256(uint24(key)));
    }

    function _swap(address tokenIn, address tokenOut, int24 key, address recipient, uint256 amountIn, uint256 minOut)
        internal
        returns (uint256 out)
    {
        (out,,,) = _quote(tokenIn, tokenOut, amountIn, key);
        require(out >= minOut, "Too little received");
        if (msg.value > 0) {
            require(tokenIn == weth && msg.value == amountIn, "bad value");
        } else {
            MockToken(tokenIn).transferFrom(msg.sender, address(this), amountIn);
        }
        MockToken(tokenOut).mint(recipient, out);
    }
}

/// Enumerable ERC-721 position manager with both mint ABIs. Liquidity is
/// the sum of the deposited amounts; removed liquidity pays out pro rata.
contract MockPositionManager {
    struct Position {
        address token0;
        address token1;
        int24 key;
        int24 tickLower;
        int24 tickUpper;
        uint128 liquidity;
        uint256 amount0;
        uint256 amount1;
        uint128 owed0;
        uint128 owed1;
    }

    struct MintArgs {
        address token0;
        address token1;
        int24 key;
        int24 spacing;
        int24 tickLower;
        int24 tickUpper;
        uint256 amount0Desired;
        uint256 amount1Desired;
        uint256 amount0Min;
        uint256 amount1Min;
        address recipient;
        uint256 deadline;
    }

    struct V3MintParams {
        address token0;
        address token1;
        uint24 fee;
        int24 tickLower;
        int24 tickUpper;
        uint256 amount0Desired;
        uint256 amount1Desired;
        uint256 amount0Min;
        uint256 amount1Min;
        address recipient;
        uint256 deadline;
    }

    struct CLMintParams {
        address token0;
        address token1;
        int24 tickSpacing;
        int24 tickLower;
        int24 tickUpper;
        uint256 amount0Desired;
        uint256 amount1Desired;
        uint256 amount0Min;
        uint256 amount1Min;
        address recipient;
        uint256 deadline;
        uint160 sqrtPriceX96;
    }

    struct DecreaseLiquidityParams {
        uint256 tokenId;
        uint128 liquidity;
        uint256 amount0Min;
        uint256 amount1Min;
        uint256 deadline;
    }

    struct CollectParams {
        uint256 tokenId;
        address recipient;
        uint128 amount0Max;
        uint128 amount1Max;
    }

    uint256 public nextId = 1;
    mapping(uint256 => Position) internal pos;
    mapping(uint256 => address) public ownerOf;
    mapping(uint256 => address) public getApproved;
    mapping(address => uint256[]) internal owned;

    event Transfer(address indexed from, address indexed to, uint256 indexed tokenId);

    function balanceOf(address owner) external view returns (uint256) {
        return owned[owner].length;
    }

    function tokenOfOwnerByIndex(address owner, uint256 index) external view returns (uint256) {
        return owned[owner][index];
    }

    function positions(uint256 tokenId)
        external
        view
        returns (uint96, address, address, address, uint24, int24, int24, uint128, uint256, uint256, uint128, uint128)
    {
        Position memory p = pos[tokenId];
        return (0, address(0), p.token0, p.token1, uint24(p.key), p.tickLower, p.tickUpper, p.liquidity, 0, 0, p.owed0, p.owed1);
    }

    /// setOwed accrues uncollected fees (collect mints them).
    function setOwed(uint256 tokenId, uint128 owed0, uint128 owed1) external {
        pos[tokenId].owed0 = owed0;
        pos[tokenId].owed1 = owed1;
    }

    function mint(V3MintParams calldata p) external payable returns (uint256, uint128, uint256, uint256) {
        return _mint(
            MintArgs(
                p.token0,
                p.token1,
                int24(p.fee),
                _spacing(p.fee),
                p.tickLower,
                p.tickUpper,
                p.amount0Desired,
                p.amount1Desired,
                p.amount0Min,
                p.amount1Min,
                p.recipient,
                p.deadline
            )
        );
    }

    function mint(CLMintParams calldata p) external payable returns (uint256, uint128, uint256, uint256) {
        require(p.sqrtPriceX96 == 0, "pool exists");
        return _mint(
            MintArgs(
                p.token0,
                p.token1,
                p.tickSpacing,
                p.tickSpacing,
                p.tickLower,
                p.tickUpper,
                p.amount0Desired,
                p.amount1Desired,
                p.amount0Min,
                p.amount1Min,
                p.recipient,
                p.deadline
            )
        );
    }

    function decreaseLiquidity(DecreaseLiquidityParams calldata p) external payable returns (uint256 a0, uint256 a1) {
        require(_authorized(msg.sender, p.tokenId), "Not approved");
        require(block.timestamp <= p.deadline, "Transaction too old");
        Position storage s = pos[p.tokenId];
        require(p.liquidity > 0 && p.liquidity <= s.liquidity, "bad liquidity");
        a0 = s.amount0 * p.liquidity / s.liquidity;
        a1 = s.amount1 * p.liquidity / s.liquidity;
        require(a0 >= p.amount0Min && a1 >= p.amount1Min, "Price slippage check");
        s.amount0 -= a0;
        s.amount1 -= a1;
        s.liquidity -= p.liquidity;
        s.owed0 += uint128(a0);
        s.owed1 += uint128(a1);
    }

    function collect(CollectParams calldata p) external payable returns (uint256 a0, uint256 a1) {
        require(_authorized(msg.sender, p.tokenId), "Not approved");
        Position storage s = pos[p.tokenId];
        a0 = s.owed0 < p.amount0Max ? s.owed0 : p.amount0Max;
        a1 = s.owed1 < p.amount1Max ? s.owed1 : p.amount1Max;
        s.owed0 -= uint128(a0);
        s.owed1 -= uint128(a1);
        MockToken(s.token0).mint(p.recipient, a0);
        MockToken(s.token1).mint(p.recipient, a1);
    }

    function burn(uint256 tokenId) external payable {
        require(_authorized(msg.sender, tokenId), "Not approved");
        Position storage s = pos[tokenId];
        require(s.liquidity == 0 && s.owed0 == 0 && s.owed1 == 0, "Not cleared");
        delete pos[tokenId];
        _transfer(ownerOf[tokenId], address(0), tokenId);
    }

    function approve(address to, uint256 tokenId) external {
        require(ownerOf[tokenId] == msg.sender, "not owner");
        getApproved[tokenId] = to;
    }

    function transferFrom(address from, address to, uint256 tokenId) public {
        require(ownerOf[tokenId] == from && _authorized(msg.sender, tokenId), "Not approved");
        _transfer(from, to, tokenId);
    }

    function safeTransferFrom(address from, address to, uint256 tokenId) external {
        transferFrom(from, to, tokenId);
        if (to.code.length > 0) {
            bytes4 ret = IERC721Receiver(to).onERC721Received(msg.sender, from, tokenId, "");
            require(ret == IERC721Receiver.onERC721Received.selector, "bad receiver");
        }
    }

    function _spacing(uint24 fee) internal pure returns (int24) {
        if (fee == 100) return 1;
        if (fee == 500) return 10;
        if (fee == 2500) return 50;
        if (fee == 3000) return 60;
        if (fee == 10000) return 200;
        revert("bad fee");
    }

    function _mint(MintArgs memory a) internal returns (uint256 id, uint128 liquidity, uint256, uint256) {
        require(a.token0 < a.token1, "unsorted tokens");
        require(block.timestamp <= a.deadline, "Transaction too old");
        require(a.tickLower >= -887272 && a.tickUpper <= 887272 && a.tickLower < a.tickUpper, "TLM");
        require(a.tickLower % a.spacing == 0 && a.tickUpper % a.spacing == 0, "tick not on spacing");
        require(a.amount0Desired >= a.amount0Min && a.amount1Desired >= a.amount1Min, "Price slippage check");
        MockToken(a.token0).transferFrom(msg.sender, address(this), a.amount0Desired);
        MockToken(a.token1).transferFrom(msg.sender, address(this), a.amount1Desired);
        id = nextId++;
        liquidity = uint128(a.amount0Desired + a.amount1Desired);
        pos[id] = Position(
            a.token0, a.token1, a.key, a.tickLower, a.tickUpper, liquidity, a.amount0Desired, a.amount1Desired, 0, 0
        );
        _transfer(address(0), a.recipient, id);
        return (id, liquidity, a.amount0Desired, a.amount1Desired);
    }

    function _authorized(address spender, uint256 tokenId) internal view returns (bool) {
        address owner = ownerOf[tokenId];
        return owner != address(0) && (spender == owner || getApproved[tokenId] == spender);
    }

    function _transfer(address from, address to, uint256 tokenId) internal {
        if (from != address(0)) {
            uint256[] storage list = owned[from];
            for (uint256 i = 0; i < list.length; i++) {
                if (list[i] == tokenId) {
                    list[i] = list[list.length - 1];
                    list.pop();
                    break;
                }
            }
        }
        if (to != address(0)) owned[to].push(tokenId);
        ownerOf[tokenId] = to;
        getApproved[tokenId] = address(0);
        emit Transfer(from, to, tokenId);
    }
}

/// PancakeSwap MasterChef V3: stakes positions sent with safeTransferFrom.
contract MockMasterChef is IERC721Receiver {
    struct UserPositionInfo {
        uint128 liquidity;
        uint128 boostLiquidity;
        int24 tickLower;
        int24 tickUpper;
        uint256 rewardGrowthInside;
        uint256 reward;
        address user;
        uint256 pid;
        uint256 boostMultiplier;
    }

    MockPositionManager public pm;
    bool public eligible = true;
    uint256 public reward;
    mapping(uint256 => UserPositionInfo) public userPositionInfos;

    constructor(MockPositionManager pm_, uint256 reward_) {
        pm = pm_;
        reward = reward_;
    }

    function setEligible(bool eligible_) external {
        eligible = eligible_;
    }

    function onERC721Received(address, address from, uint256 tokenId, bytes calldata) external returns (bytes4) {
        require(msg.sender == address(pm), "not pm");
        require(eligible, "InvalidNFT");
        userPositionInfos[tokenId] = UserPositionInfo(0, 0, 0, 0, 0, 0, from, 1, 0);
        return IERC721Receiver.onERC721Received.selector;
    }

    function pendingCake(uint256 tokenId) external view returns (uint256) {
        return userPositionInfos[tokenId].pid != 0 ? reward : 0;
    }

    function withdraw(uint256 tokenId, address to) external returns (uint256 paid) {
        require(userPositionInfos[tokenId].user == msg.sender, "Not owner");
        paid = reward;
        delete userPositionInfos[tokenId];
        pm.safeTransferFrom(address(this), to, tokenId);
    }
}

/// Aerodrome CL gauge: stakes approved positions.
contract MockGauge is IERC721Receiver {
    MockPositionManager public pm;
    uint256 public reward;
    mapping(address => mapping(uint256 => bool)) public stakedContains;

    constructor(MockPositionManager pm_, uint256 reward_) {
        pm = pm_;
        reward = reward_;
    }

    function deposit(uint256 tokenId) external {
        pm.safeTransferFrom(msg.sender, address(this), tokenId);
        stakedContains[msg.sender][tokenId] = true;
    }

    function withdraw(uint256 tokenId) external {
        require(stakedContains[msg.sender][tokenId], "not staked");
        stakedContains[msg.sender][tokenId] = false;
        pm.safeTransferFrom(address(this), msg.sender, tokenId);
    }

    function earned(address account, uint256 tokenId) external view returns (uint256) {
        return stakedContains[account][tokenId] ? reward : 0;
    }

    function getReward(uint256) external {}

    function onERC721Received(address, address, uint256, bytes calldata) external pure returns (bytes4) {
        return IERC721Receiver.onERC721Received.selector;
    }
}
