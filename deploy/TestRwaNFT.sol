// SPDX-License-Identifier: MIT
pragma solidity ^0.8.20;

// Sepolia RWA 凭证测试合约（最小自包含 ERC721，无第三方依赖，Remix 直接编译部署）
// 与中台 eth.go ABI 约定对齐：mint(address,uint256) / burn(uint256) / ownerOf / totalSupply
// Transfer 事件 tokenId 为 indexed（标准 ERC721 风格，中台索引器已兼容解析）
contract TestRwaNFT {
    string public name = "Test RWA Certificate";
    string public symbol = "TRWA";
    address public immutable owner;

    uint256 public totalSupply;
    mapping(uint256 => address) private _owners;
    mapping(address => uint256) public balanceOf;

    event Transfer(address indexed from, address indexed to, uint256 indexed tokenId);

    modifier onlyOwner() {
        require(msg.sender == owner, "not owner");
        _;
    }

    constructor() {
        owner = msg.sender;
    }

    // 铸造凭证（仅合约 owner=中台 operator 广播调用）
    function mint(address to, uint256 tokenId) external onlyOwner {
        require(_owners[tokenId] == address(0), "already minted");
        _owners[tokenId] = to;
        balanceOf[to] += 1;
        totalSupply += 1;
        emit Transfer(address(0), to, tokenId);
    }

    // 销毁凭证：token 持有者或合约 owner 可调用
    function burn(uint256 tokenId) external {
        address holder = _owners[tokenId];
        require(holder != address(0), "not exist");
        require(msg.sender == holder || msg.sender == owner, "not authorized");
        _owners[tokenId] = address(0);
        balanceOf[holder] -= 1;
        totalSupply -= 1;
        emit Transfer(holder, address(0), tokenId);
    }

    function ownerOf(uint256 tokenId) external view returns (address) {
        require(_owners[tokenId] != address(0), "not exist");
        return _owners[tokenId];
    }

    function _transfer(address from, address to, uint256 tokenId) internal {
        require(_owners[tokenId] == from, "not owner");
        _owners[tokenId] = to;
        balanceOf[from] -= 1;
        balanceOf[to] += 1;
        emit Transfer(from, to, tokenId);
    }

    // 标准 ERC721 转移接口（合规校验在中台业务层）
    function transferFrom(address from, address to, uint256 tokenId) external {
        require(msg.sender == _owners[tokenId], "not owner");
        _transfer(from, to, tokenId);
    }
}
